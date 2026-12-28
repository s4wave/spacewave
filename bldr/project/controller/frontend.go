//go:build !js

package bldr_project_controller

import (
	"context"
	"crypto/rand"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/promise"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	js_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
	vite "github.com/s4wave/spacewave/bldr/web/bundler/vite"
	vite_compiler "github.com/s4wave/spacewave/bldr/web/bundler/vite/compiler"
	web_entrypoint_index "github.com/s4wave/spacewave/bldr/web/entrypoint/index"
	web_fetch "github.com/s4wave/spacewave/bldr/web/fetch"
	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
	web_pkg_external "github.com/s4wave/spacewave/bldr/web/pkg/external"
	"github.com/sirupsen/logrus"
)

// refreshExports is the upstream React plugin's module boundary. Every compiler
// borrows the document's bootstrap runtime so renderer and family state agree.
const refreshExports = "register, injectIntoGlobalHook, createSignatureFunctionForTransform, " +
	"registerExportsForReactRefresh, validateRefreshBoundaryAndEnqueueUpdate, __hmr_import"

// FrontendService owns the project's current development environment.
// The project Controller constructs and configures it, and other packages reach
// it through Controller.GetFrontendService. The Controller serializes
// configuration and shutdown. RPC methods run concurrently.
type FrontendService struct {
	// le records environment failures and recovery.
	le *logrus.Entry
	// bus supplies the project's compiler dependencies.
	bus bus.Bus
	// run serializes configuration changes and joins replaced environments.
	run *routine.StateRoutineContainer[*vite.DevelopmentConfig]
	// ready publishes the current compiler capability to waiting RPC calls.
	ready *promise.PromiseContainer[*frontendEnvironment]
	// active permits nonblocking validation of session-bound requests.
	active atomic.Pointer[frontendEnvironment]
	// bcast guards the first configuration and wakes early Watch calls.
	bcast broadcast.Broadcast
	// configured distinguishes a disabled frontend from one not initialized yet.
	configured bool
	// desiredEntrypoints holds the latest configured entrypoints so requests for
	// newly added entrypoints wait for in-place wrapper registration.
	desiredEntrypoints []string
	// activeEntrypoints holds the entrypoints acknowledged by the active compiler.
	activeEntrypoints []string
	// watchCount tracks active browser Watch subscribers for reload merging.
	watchCount atomic.Int32
	// reporter formats and merges page ReloadEvents into one terminal line.
	reporter *frontend.ReloadReporter
}

// frontendEnvironment is a ready compiler capability, valid until ctx ends.
type frontendEnvironment struct {
	// ctx ends when this environment is replaced or released.
	ctx context.Context
	// client connects to the managed compiler process.
	client vite.SRPCViteBundlerClient
	// result identifies the compiler session and its private HTTP endpoint.
	result *vite.DevelopmentResult
	// proxy forwards module requests while preserving cancellation and queries.
	proxy *httputil.ReverseProxy
}

// newFrontendService constructs a service without starting its compiler.
func newFrontendService(le *logrus.Entry, b bus.Bus) *FrontendService {
	f := &FrontendService{
		le:       le,
		bus:      b,
		ready:    promise.NewPromiseContainer[*frontendEnvironment](),
		reporter: frontend.NewReloadReporter(le),
	}
	f.run = routine.NewStateRoutineContainerWithLoggerVT[*vite.DevelopmentConfig](le, routine.WithRetry(&backoff.Backoff{}))
	f.run.SetStateRoutine(f.execute)
	return f
}

// start configures the frontend and binds its compiler to the controller context.
func (f *FrontendService) start(ctx context.Context, conf *Config) error {
	// Validate and apply configuration before starting the compiler.
	if err := f.configure(conf); err != nil {
		return err
	}

	// Retain the controller context for the configured environment.
	f.run.SetContext(ctx, true)
	return nil
}

// configure replaces the graph only when its configured inputs change.
func (f *FrontendService) configure(cc *Config) error {
	// Build the compiler configuration from the project's JS manifests.
	conf := &vite.DevelopmentConfig{
		RootDir:         cc.GetSourcePath(),
		DistDir:         filepath.Join(cc.GetWorkingPath(), "src"),
		CacheDir:        filepath.Join(cc.GetWorkingPath(), "frontend", "vite-cache"),
		ExternalPkgs:    slices.Clone(web_pkg_external.BldrExternal),
		RoutePrefix:     cc.GetFrontendRoutePrefix(),
		ExternalChanges: cc.GetFrontendExternalChanges(),
	}

	// Collect each JS builder's excluded web packages and frontend/backend modules.
	configured := false
	hasBackendModule := false
	for id, manifest := range cc.GetProjectConfig().GetManifests() {
		builder := manifest.GetBuilder()
		if builder.GetId() != js_compiler.ConfigID {
			continue
		}
		js := &js_compiler.Config{}
		if err := unmarshalBuilderConfig(f.le, id, "JS", builder.GetConfig(), js); err != nil {
			return err
		}
		js.FlattenBuildTypes(bldr_manifest.BuildType_DEV)
		js.FlattenPlatformTypes(bldr_platform.NewJsPlatform())
		for _, pkg := range js.GetWebPkgs() {
			if pkg.GetExclude() {
				conf.WebPkgIds = append(conf.WebPkgIds, pkg.GetId())
			}
		}
		for _, module := range js.GetModules() {
			if module.GetKind() == js_compiler.JsModuleKind_JS_MODULE_KIND_BACKEND {
				hasBackendModule = true
				continue
			}
			if module.GetKind() != js_compiler.JsModuleKind_JS_MODULE_KIND_FRONTEND {
				continue
			}
			conf.Entrypoints = append(conf.Entrypoints, path.Clean(module.GetPath()))
			paths := append(slices.Clone(js.GetViteConfigPaths()), module.GetViteConfigPaths()...)
			for i, configPath := range paths {
				paths[i] = path.Clean(configPath)
			}
			disableProjectConfig := js.GetViteDisableProjectConfig() || module.GetDisableProjectConfig()
			if configured && (!slices.Equal(conf.ConfigPaths, paths) || conf.DisableProjectConfig != disableProjectConfig) {
				return errors.New("project frontend modules must share one Vite configuration")
			}
			conf.ConfigPaths = paths
			conf.DisableProjectConfig = disableProjectConfig
			configured = true
		}
	}

	// The startup view joins the application graph after Bldr connects.
	startup, err := cc.GetProjectConfig().GetStart().ParseWebStartupPath()
	if err != nil {
		return err
	}
	if startup != "" {
		conf.Entrypoints = append(conf.Entrypoints, startup)
	}

	// Sort and deduplicate the collected entrypoints and excluded web packages.
	slices.Sort(conf.Entrypoints)
	conf.Entrypoints = slices.Compact(conf.Entrypoints)
	slices.Sort(conf.WebPkgIds)
	conf.WebPkgIds = slices.Compact(conf.WebPkgIds)
	if len(conf.Entrypoints) == 0 && !hasBackendModule {
		conf = nil
	}

	// Apply entrypoint-only changes in place without restarting the compiler.
	prev := f.run.GetState()
	if prev != nil && conf != nil && configsDifferOnlyByEntrypoints(prev, conf) {
		f.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			f.desiredEntrypoints = slices.Clone(conf.Entrypoints)
			broadcast()
		})
		if env := f.active.Load(); env != nil && env.ctx.Err() == nil {
			if _, err := env.client.UpdateDevelopmentEntrypoints(env.ctx, &vite.UpdateDevelopmentEntrypointsRequest{
				Entrypoints: conf.Entrypoints,
			}); err == nil {
				f.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
					prev.Entrypoints = slices.Clone(conf.Entrypoints)
					f.activeEntrypoints = slices.Clone(conf.Entrypoints)
					broadcast()
				})
				return nil
			}
		}
	}

	// Replace the compiler state, clearing it when no entrypoints remain.
	f.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if conf != nil {
			f.desiredEntrypoints = slices.Clone(conf.Entrypoints)
		} else {
			f.desiredEntrypoints = nil
			f.activeEntrypoints = nil
		}
		broadcast()
	})
	f.run.SetState(conf)

	// Release attachment calls only after the first configuration is visible.
	f.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if !f.configured {
			f.configured = true
			broadcast()
		}
	})
	return nil
}

// execute publishes one session and joins its compiler before any replacement.
func (f *FrontendService) execute(ctx context.Context, config *vite.DevelopmentConfig) error {
	// Reset the environment promise so a new session cannot serve the old one.
	f.ready.SetPromise(nil)
	defer func() {
		f.active.Store(nil)
		f.ready.SetPromise(nil)
	}()

	// Start a compiler controller that owns the managed compiler process.
	compiler, err := vite_compiler.NewController(f.le, f.bus, &vite_compiler.Config{})
	if err != nil {
		f.ready.SetResult(nil, err)
		return err
	}
	defer compiler.Close()
	if err := compiler.Execute(ctx); err != nil {
		f.ready.SetResult(nil, err)
		return err
	}

	// Clone the config and assign a short unique development session id.
	conf := config.CloneVT()

	// The session id appears in every module URL. 40 random bits keep the
	// id short while still distinguishing one environment from the one it
	// replaced.
	conf.SessionId = strings.ToLower(rand.Text()[:8])
	err = compiler.RunDevelopment(ctx, conf, func(client vite.SRPCViteBundlerClient, result *vite.DevelopmentResult) {
		// Publish each ready compiler session as the service's active environment.
		target, parseErr := url.Parse(result.GetPrivateUrl())
		if parseErr != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" {
			f.ready.SetResult(nil, errors.New("frontend compiler returned an invalid private address"))
			return
		}

		// The authenticated Bldr route targets Vite's private listener.
		// Its Host must identify that listener, independently of the
		// browser's public origin.
		env := &frontendEnvironment{ctx: ctx, client: client, result: result, proxy: &httputil.ReverseProxy{
			Rewrite: func(request *httputil.ProxyRequest) { request.SetURL(target) },
		}}
		env.proxy.FlushInterval = -1
		f.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			f.activeEntrypoints = slices.Clone(result.GetSession().GetEntrypoints())
			broadcast()
		})
		f.active.Store(env)
		f.ready.SetResult(env, nil)
	})

	// Report a failure only when the session itself failed, not cancellation.
	if err != nil && ctx.Err() == nil {
		f.ready.SetResult(nil, err)
	}
	return err
}

// Close cancels and joins the current environment before returning.
func (f *FrontendService) Close() {
	if done, _, _ := f.run.SetStateRoutine(nil); done != nil {
		<-done
	}
	f.reporter.Close()
}

// Watch forwards the compiler snapshot and ordered events for one session.
func (f *FrontendService) Watch(req *frontend.WatchRequest, stream frontend.SRPCFrontend_WatchStream) error {
	// Track active frontend page subscribers so multi-page reload reports can merge.
	isBackend := req.GetEnvironment() == "backend"
	if !isBackend {
		f.watchCount.Add(1)
		defer f.watchCount.Add(-1)
	}

	// Wait for the project controller to configure this service after it is published.
	ctx := stream.Context()
	for {
		var configured bool
		var waitCh <-chan struct{}
		f.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			configured = f.configured
			waitCh = getWaitCh()
		})
		if configured {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}

	// Report a genuinely disabled frontend after configuration completes.
	if f.run.GetState() == nil {
		return stream.Send(&frontend.Event{Session: &frontend.Session{Id: "disabled", RoutePrefix: "/b/fe/disabled/"}})
	}

	// Forward the current compiler session once its process is ready.
	env, err := f.ready.Await(ctx)
	if err != nil {
		return err
	}
	watch, err := env.client.WatchDevelopment(ctx, req)
	if err != nil {
		return err
	}
	defer watch.Close()
	for {
		event, err := watch.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := stream.Send(event); err != nil {
			return err
		}
	}
}

// Send handles client reload reports and rejects Vite payloads for an expired session.
func (f *FrontendService) Send(ctx context.Context, req *frontend.SendRequest) (*frontend.SendResponse, error) {
	// Record client reload reports even when the session just changed or closed.
	if ev := req.GetReloadEvent(); ev.GetRung() != frontend.ReloadRung_RELOAD_RUNG_UNKNOWN {
		f.reporter.Report(ev, int(f.watchCount.Load()))
		if req.GetPayload() == "" {
			return &frontend.SendResponse{}, nil
		}
	}

	// Forward opaque Vite client payloads only to the matching active session.
	env := f.active.Load()
	if env == nil || env.ctx.Err() != nil || req.GetSessionId() != env.result.GetSession().GetId() {
		return nil, errors.New("frontend session expired")
	}
	return env.client.SendDevelopment(ctx, req)
}

// Invoke executes one Vite module runner invoke request against the active session.
func (f *FrontendService) Invoke(ctx context.Context, req *frontend.InvokeRequest) (*frontend.InvokeResponse, error) {
	// Wait for the compiler session to be ready before invoking a module fetch.
	env, err := f.ready.Await(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetSessionId() != "" && req.GetSessionId() != env.result.GetSession().GetId() {
		return nil, errors.New("frontend session expired")
	}
	return env.client.InvokeDevelopment(ctx, req)
}

// Change reports source edits the attaching owner already wrote to the source root.
// An environment that is not ready yet reads the edited files when it starts.
func (f *FrontendService) Change(ctx context.Context, changes []*vite.DevelopmentChange) error {
	env := f.active.Load()
	if env == nil || env.ctx.Err() != nil || len(changes) == 0 {
		return nil
	}
	_, err := env.client.ChangeDevelopment(ctx, &vite.ChangeDevelopmentRequest{Changes: changes})
	return err
}

// Fetch serves module requests using the existing streamed HTTP protocol.
func (f *FrontendService) Fetch(stream frontend.SRPCFrontend_FetchStream) error {
	return web_fetch.HandleFetch(stream, f.ServeHTTP)
}

// ServeHTTP forwards only the current same-origin module namespace.
func (f *FrontendService) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	// Reject module requests that are not read-only GET or HEAD.
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		rw.Header().Set("Allow", "GET, HEAD")
		http.Error(rw, "frontend modules are read-only", http.StatusMethodNotAllowed)
		return
	}
	env := f.active.Load()

	// Serve session-independent bootstrap assets for native hosts (Electron/Saucer).
	if bootPath, ok := cutFrontendBootstrapPath(req.URL.Path); ok {
		f.serveRoutedBootstrap(rw, req, bootPath)
		return
	}

	// Serve session-free shared-package facades by forwarding to the active
	// compiler session's @bldr-facade virtual module without redirecting.
	if env != nil && env.ctx.Err() == nil {
		if facadeRest, ok := cutFrontendFacadePath(req.URL.Path, env.result.GetSession()); ok {
			proxied := req.Clone(req.Context())
			proxied.URL.Path = env.result.GetSession().GetRoutePrefix() + "@bldr-facade/" + facadeRest
			rw.Header().Set("Cache-Control", "no-store")
			env.proxy.ServeHTTP(rw, proxied)
			return
		}
	}

	// Redirect entrypoint paths to the session's route prefix, waiting briefly
	// when a newly configured entrypoint is being registered in place.
	if entrypoint, ok := strings.CutPrefix(req.URL.Path, frontend.EntrypointRoutePrefix); ok && env != nil && env.ctx.Err() == nil {
		if !f.waitEntrypointActive(req.Context(), env, entrypoint) {
			http.NotFound(rw, req)
			return
		}
		target := &url.URL{
			Path:     env.result.GetSession().GetRoutePrefix() + frontend.ViewWrapperRoutePrefix + entrypoint,
			RawQuery: req.URL.RawQuery,
		}
		rw.Header().Set("Cache-Control", "no-store")
		http.Redirect(rw, req, target.String(), http.StatusTemporaryRedirect)
		return
	}
	if env == nil || env.ctx.Err() != nil || !strings.HasPrefix(req.URL.Path, env.result.GetSession().GetRoutePrefix()) {
		http.Error(rw, "frontend session expired", http.StatusGone)
		return
	}
	if req.URL.Path == env.result.GetSession().GetRoutePrefix()+"@react-refresh" {
		rw.Header().Set("Content-Type", "text/javascript")
		rw.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(rw, "const runtime = globalThis.__bldrReactRefresh;\n"+
			"if (!runtime) throw new Error('Live React editing requires a Bldr development client');\n"+
			"export const {"+refreshExports+"} = runtime; export default runtime;\n")
		return
	}

	// Forward all other requests through the environment's reverse proxy.
	// Vite's caching headers pass through: sources revalidate by ETag, and
	// optimized dependencies are immutable under their version query. The
	// route prefix identifies the compiler session, so cached URLs never
	// span sessions.
	env.proxy.ServeHTTP(rw, req)
}

// ServeBootstrap establishes React Refresh before the canonical renderer loads.
// Only compiler runtime code uses this route. Application modules use Fetch.
func (f *FrontendService) ServeBootstrap(rw http.ResponseWriter, req *http.Request, entrypoint, startup string) {
	// Serve a passthrough boot module when the frontend is disabled.
	if f.run.GetState() == nil {
		rw.Header().Set("Content-Type", "text/javascript")
		rw.Header().Set("Cache-Control", "no-store")
		entry := strconv.Quote("/" + strings.TrimPrefix(entrypoint, "/"))
		_, _ = io.WriteString(rw, "await import("+entry+");\n")
		return
	}
	env, err := f.ready.Await(req.Context())
	if err != nil {
		http.Error(rw, err.Error(), http.StatusServiceUnavailable)
		return
	}

	// Set the module response headers after the environment becomes ready.
	rw.Header().Set("Content-Type", "text/javascript")
	rw.Header().Set("Cache-Control", "no-store")
	refreshPath := "/bldr-dev/frontend-refresh/" + env.result.GetSession().GetId() + ".mjs"
	switch req.URL.Path {
	// Serve the frontend boot module and its per-session refresh runtime.
	case "/bldr-dev/frontend-boot.mjs":
		refresh := strconv.Quote(refreshPath)
		entry := strconv.Quote("/" + strings.TrimPrefix(entrypoint, "/"))
		boot := "import " + refresh + "; window.__bldrFrontendEnabled = true;"
		svcID, routeErr := frontend.RouteService(env.result.GetSession().GetRoutePrefix())
		if routeErr == nil && svcID != "" && svcID != "devtool/"+frontend.SRPCFrontendServiceID {
			boot += " window.__bldrFrontendServiceId = " + strconv.Quote(svcID) + ";"
		}
		if startup != "" {
			boot += " window.__bldrFrontendStartup = " + strconv.Quote(startup) + ";"
		}
		_, _ = io.WriteString(rw, boot+" await import("+entry+");\n")
	case refreshPath:
		_, _ = io.WriteString(rw, env.result.GetRefreshRuntime())
		if env.result.GetRefreshRuntime() == "" {
			return
		}
		_, _ = io.WriteString(rw, "\nif (!globalThis.__bldrReactRefresh) {\n"+
			"globalThis.__bldrReactRefresh = {"+refreshExports+"};\n"+
			"injectIntoGlobalHook(window); window.$RefreshReg$ = () => {}; "+
			"window.$RefreshSig$ = () => type => type; "+
			"window.__vite_plugin_react_preamble_installed__ = true;\n}\n")
	default:
		http.Error(rw, "frontend session expired", http.StatusGone)
	}
}

// WebPkgImports returns the shared package bindings for the document's import
// map once the compiler is ready. A disabled frontend returns nil at once.
// The document declares them in its single map, since Firefox rejects any
// map added after the first.
func (f *FrontendService) WebPkgImports(ctx context.Context) (map[string]string, error) {
	if f.run.GetState() == nil {
		return nil, nil
	}
	env, err := f.ready.Await(ctx)
	if err != nil {
		return nil, err
	}
	return f.webPkgImports(env.result.GetWebPkgImports()), nil
}

// webPkgImports returns the document import map entries for excluded packages.
// The compiler map overrides the default /b/pkg route for each id, so a
// ready graph can serve editable source while an empty result still binds
// the packages the startup view imports.
func (f *FrontendService) webPkgImports(compiler map[string]string) map[string]string {
	// Read the excluded package ids from the configured graph.
	var ids []string
	if conf := f.run.GetState(); conf != nil {
		ids = conf.GetWebPkgIds()
	}
	if len(ids) == 0 && len(compiler) == 0 {
		return nil
	}

	// Bind each excluded package at the shared route, then overlay the compiler.
	imports := make(map[string]string, len(ids)+len(compiler))
	for _, id := range ids {
		imports[web_pkg.ImportSpecifierPrefix+id+"/"] = "/b/pkg/" + id + "/"
	}
	maps.Copy(imports, compiler)
	return imports
}

// GetFrontendService returns the development service, if enabled for this project.
func (c *Controller) GetFrontendService() *FrontendService { return c.frontend }

// configsDifferOnlyByEntrypoints reports whether two DevelopmentConfigs match
// in every field except Entrypoints, allowing an in-place entrypoint update.
func configsDifferOnlyByEntrypoints(a, b *vite.DevelopmentConfig) bool {
	return a.GetRootDir() == b.GetRootDir() &&
		a.GetDistDir() == b.GetDistDir() &&
		a.GetCacheDir() == b.GetCacheDir() &&
		a.GetRoutePrefix() == b.GetRoutePrefix() &&
		a.GetExternalChanges() == b.GetExternalChanges() &&
		a.GetDisableProjectConfig() == b.GetDisableProjectConfig() &&
		slices.Equal(a.GetConfigPaths(), b.GetConfigPaths()) &&
		slices.Equal(a.GetExternalPkgs(), b.GetExternalPkgs()) &&
		slices.Equal(a.GetWebPkgIds(), b.GetWebPkgIds())
}

// waitEntrypointActive reports whether entrypoint is served by env, waiting on
// bcast while an in-place entrypoint update is applying for a desired entry.
func (f *FrontendService) waitEntrypointActive(
	ctx context.Context,
	env *frontendEnvironment,
	entrypoint string,
) bool {
	// Wait while entrypoint is desired but not yet acknowledged by the compiler.
	for {
		var active, desired bool
		var waitCh <-chan struct{}
		f.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			active = hasEntrypoint(f.activeEntrypoints, env.result.GetSession().GetEntrypoints(), entrypoint)
			desired = hasEntrypoint(f.desiredEntrypoints, nil, entrypoint)
			waitCh = getWaitCh()
		})
		if active {
			return true
		}
		if !desired {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-env.ctx.Done():
			return false
		case <-waitCh:
		}
	}
}

// cutFrontendBootstrapPath extracts the bootstrap suffix after /__bldr-bootstrap/.
func cutFrontendBootstrapPath(reqPath string) (string, bool) {
	_, suffix, ok := strings.Cut(reqPath, "/__bldr-bootstrap/")
	return suffix, ok
}

// cutFrontendFacadePath extracts the shared-package subpath after the
// session's base route prefix + "facade/" (for example "/b/fe/facade/" or
// "/b/fe/rpc/<svc>/facade/"), avoiding matches inside normal module paths.
func cutFrontendFacadePath(reqPath string, sess *frontend.Session) (string, bool) {
	basePrefix := strings.TrimSuffix(sess.GetRoutePrefix(), sess.GetId()+"/")
	if basePrefix == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(reqPath, basePrefix+"facade/")
	return rest, ok && rest != ""
}

// serveRoutedBootstrap serves the refresh runtime, boot module, and import-map
// JSON over the Frontend Fetch route so Electron and Saucer reuse one transport.
func (f *FrontendService) serveRoutedBootstrap(rw http.ResponseWriter, req *http.Request, bootPath string) {
	// Wait for the compiler session before answering bootstrap requests.
	if f.run.GetState() == nil {
		http.NotFound(rw, req)
		return
	}
	env, err := f.ready.Await(req.Context())
	if err != nil {
		http.Error(rw, err.Error(), http.StatusServiceUnavailable)
		return
	}

	// Dispatch by bootstrap asset name.
	rw.Header().Set("Cache-Control", "no-store")
	switch bootPath {
	case "imports.json":
		rw.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(rw, web_entrypoint_index.ImportMap{
			Imports: f.webPkgImports(env.result.GetWebPkgImports()),
		}.String())
	case "refresh.mjs":
		rw.Header().Set("Content-Type", "text/javascript")
		_, _ = io.WriteString(rw, env.result.GetRefreshRuntime())
		if env.result.GetRefreshRuntime() == "" {
			return
		}
		_, _ = io.WriteString(rw, "\nif (!globalThis.__bldrReactRefresh) {\n"+
			"globalThis.__bldrReactRefresh = {"+refreshExports+"};\n"+
			"injectIntoGlobalHook(window); window.$RefreshReg$ = () => {}; "+
			"window.$RefreshSig$ = () => type => type; "+
			"window.__vite_plugin_react_preamble_installed__ = true;\n}\n")
	case "boot.mjs":
		entry := "/entrypoint.mjs"
		switch req.URL.Query().Get("entry") {
		case "./entrypoint.mjs":
			entry = "./entrypoint.mjs"
		case "/boot.mjs", "./boot.mjs":
			entry = "/boot.mjs"
		}
		routePrefix := env.result.GetSession().GetRoutePrefix()
		basePrefix := strings.TrimSuffix(routePrefix, env.result.GetSession().GetId()+"/")
		refresh := strconv.Quote(basePrefix + "__bldr-bootstrap/refresh.mjs?s=" + env.result.GetSession().GetId())
		svcID, _ := frontend.RouteService(routePrefix)
		rw.Header().Set("Content-Type", "text/javascript")
		boot := "import " + refresh + "; window.__bldrFrontendEnabled = true;"
		if svcID != "" {
			boot += " window.__bldrFrontendServiceId = " + strconv.Quote(svcID) + ";"
		}
		_, _ = io.WriteString(rw, boot+" await import("+strconv.Quote(entry)+");\n")
	default:
		http.NotFound(rw, req)
	}
}

// hasEntrypoint reports whether entrypoint is in active if non-nil, else fallback.
func hasEntrypoint(active, fallback []string, entrypoint string) bool {
	if active != nil {
		return slices.Contains(active, entrypoint)
	}
	return slices.Contains(fallback, entrypoint)
}

// _ asserts that the project service implements the frontend RPC contract.
var _ frontend.SRPCFrontendServer = (*FrontendService)(nil)
