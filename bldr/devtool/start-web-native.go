//go:build !js

package devtool

import (
	"context"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	bldr_project_controller "github.com/s4wave/spacewave/bldr/project/controller"
	bldr_project_watcher "github.com/s4wave/spacewave/bldr/project/watcher"
	bldr_resource "github.com/s4wave/spacewave/bldr/resource"
	web_entrypoint_index "github.com/s4wave/spacewave/bldr/web/entrypoint/index"
	web_fetch "github.com/s4wave/spacewave/bldr/web/fetch"
	web_pkg_external "github.com/s4wave/spacewave/bldr/web/pkg/external"
	web_pkg_http "github.com/s4wave/spacewave/bldr/web/pkg/http"
	web_plugin_compiler "github.com/s4wave/spacewave/bldr/web/plugin/compiler"
	web_runtime_http "github.com/s4wave/spacewave/bldr/web/runtime/http"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

const (
	// nativeWebResourcePath is the WebSocket path for the native Resource service.
	nativeWebResourcePath = "/_spacewave/resource"
	// nativeWebFrontendRPCPath is the WebSocket path for the live Frontend service.
	nativeWebFrontendRPCPath = "/bldr-dev/frontend-rpc"
	// nativeWebAppPluginID is the plugin whose Vite app bundle native web mode loads.
	nativeWebAppPluginID = "spacewave-app"
	// nativeWebPkgPluginID is the primary plugin providing shared web packages.
	nativeWebPkgPluginID = "spacewave-web"
	// nativeWebCodePluginID is the secondary plugin providing code-highlighting packages.
	nativeWebCodePluginID = "spacewave-code"
	// nativeWebCapabilityCookie is the localhost capability cookie used by spacewave web listeners.
	nativeWebCapabilityCookie = "spacewave_local_cap"
	// nativeWebReadHeaderTimeout bounds HTTP header reads on the dev listener.
	nativeWebReadHeaderTimeout = 5 * time.Second
)

// ExecuteWebNativeProject starts the checkout's frontend over HTTP while
// running plugins in native mode, either in-process or attached to an existing
// daemon web listener via WebDaemonURL.
func (a *DevtoolArgs) ExecuteWebNativeProject(ctx context.Context) (err error) {
	// Resolve the repository root and devtool state directory.
	le := a.logger
	repoRoot, stateDir, err := a.InitRepoRoot()
	if err != nil {
		return err
	}
	le.Infof("starting native web mode with state dir: %s", stateDir)

	// Skip Electron/Saucer bundling since the UI runs in an external browser.
	if err := os.Setenv(web_plugin_compiler.SkipNativeWebRendererEnvVar, "true"); err != nil {
		return err
	}

	// Exchange the daemon bootstrap token up front when attaching to an existing daemon.
	var daemonProxy *nativeWebDaemonProxy
	if a.WebDaemonURL != "" {
		daemonProxy, err = newNativeWebDaemonProxy(ctx, le, a.WebDaemonURL)
		if err != nil {
			return err
		}
	}

	// Initialize the devtool storage and bus.
	b, err := a.buildDevtoolBus(ctx, le, repoRoot, stateDir, a.Watch)
	if err != nil {
		return err
	}
	defer b.Release()

	// Start command status tracking and the devtool TUI.
	commandLogFile := a.commandLogFile()
	startMsg := "initializing native web runtime"
	if daemonProxy != nil {
		startMsg = "initializing native web frontend attached to daemon"
	}
	b.setCommandStartingWithLogFile("start web", startMsg, commandLogFile)
	ctx, stopTUI := a.startDevtoolTUI(ctx, b.GetStatusProducer(), "http://"+a.WebListenAddr)
	defer func() {
		b.finishCommandWithLogFile(ctx, "start web", commandLogFile, err)
		stopTUI()
	}()

	// Sync generated dist sources and print the devtool banner.
	if err := b.SyncDistSources(a.BldrVersion, a.BldrVersionSum, a.BldrSrcPath); err != nil {
		return err
	}
	a.writeBannerTo(os.Stderr)

	// Start the plugin storage volume for mounted manifests.
	pluginVolumeID := bldr_plugin.PluginVolumeID
	_, pluginStorageCtrlRef, err := b.StartStorageVolume(ctx, "plugins", &volume_controller.Config{
		VolumeIdAlias: []string{bldr_plugin.PluginVolumeID},
	})
	if err != nil {
		return err
	}
	defer pluginStorageCtrlRef.Release()

	// Start the project controller and wait for the evaluated configuration.
	// Standalone native web uses the devtool's live frontend graph; attached
	// mode keeps snapshot assets.
	var (
		projWatcher *bldr_project_watcher.Controller
		projCtrlRef directive.Reference
	)
	if daemonProxy == nil {
		projWatcher, projCtrlRef, err = b.StartNativeFrontendProjectController(
			ctx,
			repoRoot,
			a.ConfigPath,
			a.Remote,
			a.StartPlugins.Value(),
			false,
			"",
		)
	} else {
		projWatcher, projCtrlRef, err = b.StartProjectControllerWithStartup(
			ctx,
			repoRoot,
			a.ConfigPath,
			a.Remote,
			a.StartPlugins.Value(),
			false,
		)
	}
	if err != nil {
		return err
	}
	defer projCtrlRef.Release()
	projCtrl, err := projWatcher.WaitProjectController(ctx)
	if err != nil {
		return err
	}

	// Expose the live Frontend service on the devtool bus in standalone mode.
	var frontendService *bldr_project_controller.FrontendService
	if daemonProxy == nil {
		frontendService = projCtrl.GetFrontendService()
		relFrontendBus, err := b.RegisterFrontendServiceOnBus(ctx, frontendService)
		if err != nil {
			return err
		}
		defer relFrontendBus()
	}

	// Select and preflight either the frontend-only manifests (attached) or all
	// startup plugins (standalone native mode).
	projConf := projCtrl.GetConfig().GetProjectConfig()
	preflightRemote := a.Remote
	if preflightRemote == "" {
		preflightRemote = "devtool"
	}
	frontendPlugins := nativeWebFrontendPluginIDs(projConf)
	preflightPlugins := projectOwnedStartupPlugins(projConf)
	if daemonProxy != nil {
		preflightPlugins = frontendPlugins
	}
	if len(preflightPlugins) != 0 {
		le.WithField("plugin-count", len(preflightPlugins)).Info("preflighting native web manifests")
		if _, _, err := projCtrl.BuildManifests(
			ctx,
			preflightRemote,
			preflightPlugins,
			bldr_manifest.BuildType(a.BuildType),
			nil,
		); err != nil {
			return err
		}
	}

	// Start the native plugin scheduler so LoadPluginAssets serves checkout bundles.
	schedConf := b.newNativeSchedulerConfig(projConf, pluginVolumeID)
	schedConf.HostExportPluginIds = preflightPlugins
	schedConf.AdmissionPluginId = projConf.GetStart().GetAdmissionPluginId()
	if daemonProxy == nil {
		schedConf.AllowedHostServiceIds = append(
			schedConf.AllowedHostServiceIds,
			frontend.SRPCFrontendServiceID,
		)
		if owner := projConf.GetStart().GetAdmissionPluginId(); owner != "" {
			relAdmit, err := b.mountPluginAdmission(ctx, le, owner)
			if err != nil {
				return err
			}
			defer relAdmit()
		}
	}
	relSched, err := b.startNativePluginScheduler(ctx, schedConf)
	if err != nil {
		return err
	}
	defer relSched()

	// In standalone mode, start the native plugin host, startup plugins, and local
	// ResourceService WebSocket endpoint.
	var localResources *srpc.HTTPServer
	if daemonProxy == nil {
		relPluginHost, err := b.startNativePluginHost(ctx)
		if err != nil {
			return err
		}
		if relPluginHost != nil {
			defer relPluginHost()
		}
		projCtrl.StartStartup(ctx)

		le.Info("waiting for native resource service")
		invokers, _, invokerRef, err := bifrost_rpc.ExLookupRpcService(
			ctx, b.b, bldr_resource.SRPCResourceServiceServiceID, "", true, nil,
		)
		if err != nil {
			return errors.Wrap(err, "lookup native resource service")
		}
		if len(invokers) == 0 {
			invokerRef.Release()
			return errors.New("native resource service not found")
		}
		defer invokerRef.Release()
		localResources, err = srpc.NewHTTPServer(srpc.NewMux(invokers[0]), nativeWebResourcePath, nil)
		if err != nil {
			return errors.Wrap(err, "build native resource HTTP server")
		}
	}

	// Build an SRPC WebSocket endpoint for the live Frontend service when active.
	var frontendRPC *srpc.HTTPServer
	if frontendService != nil {
		feMux := srpc.NewMux()
		if err := frontend.SRPCRegisterFrontend(feMux, frontendService); err != nil {
			return errors.Wrap(err, "register native web frontend RPC")
		}
		frontendRPC, err = srpc.NewHTTPServer(feMux, nativeWebFrontendRPCPath, nil)
		if err != nil {
			return errors.Wrap(err, "build native web frontend HTTP server")
		}
	}

	// Start the HTTP server serving the checkout's frontend and native RPC bridge.
	srv := newNativeWebServer(ctx, le, b.b, frontendPlugins, localResources, frontendService, frontendRPC, daemonProxy)
	defer srv.Close()
	le.Info("building native web frontend assets")
	if _, err := srv.currentAssets(ctx); err != nil {
		return errors.Wrap(err, "build native web frontend assets")
	}
	lis, err := net.Listen("tcp", a.WebListenAddr)
	if err != nil {
		return errors.Wrap(err, "listen native web")
	}
	defer func() { _ = lis.Close() }()

	// Serve requests until ctx or the devtool bus stops.
	httpServer := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: nativeWebReadHeaderTimeout,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	serveErr := make(chan error, 1)
	go func() {
		err := httpServer.Serve(lis)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()
	le.Infof("listening on: %s", lis.Addr().String())
	b.setCommandRunningWithLogFile("start web", "native web dev server active on "+lis.Addr().String(), commandLogFile)

	// Block until shutdown or an unexpected listener error.
	select {
	case <-ctx.Done():
		_ = httpServer.Close()
		return nil
	case <-b.ctx.Done():
		_ = httpServer.Close()
		return nil
	case err := <-serveErr:
		return err
	}
}

// nativeWebFrontendPluginIDs returns the local checkout's frontend plugin IDs
// present in projConf in precedence order.
func nativeWebFrontendPluginIDs(projConf *bldr_project.ProjectConfig) []string {
	// Collect the preferred frontend plugins declared in this project.
	manifests := projConf.GetManifests()
	preferred := []string{nativeWebAppPluginID, nativeWebPkgPluginID, nativeWebCodePluginID}
	out := make([]string, 0, len(preferred))
	for _, id := range preferred {
		if _, ok := manifests[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

// nativeWebDaemonProxy proxies requests and WebSocket upgrades to a running
// daemon's localhost web listener with its exchanged capability cookie.
type nativeWebDaemonProxy struct {
	// le is the logger.
	le *logrus.Entry
	// target is the parsed base URL of the daemon web listener.
	target *url.URL
	// cookieValue is the exchanged spacewave_local_cap token.
	cookieValue string
	// proxy forwards HTTP and WebSocket requests to the daemon listener.
	proxy *httputil.ReverseProxy
}

// newNativeWebDaemonProxy exchanges rawURL's bootstrap secret for a capability
// cookie and returns a proxy targeting the daemon listener.
func newNativeWebDaemonProxy(ctx context.Context, le *logrus.Entry, rawURL string) (*nativeWebDaemonProxy, error) {
	// Parse the listener URL and extract any #otp= bootstrap secret.
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, errors.Wrap(err, "parse daemon web listener URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" {
		return nil, errors.Errorf("invalid daemon web listener URL %q", rawURL)
	}
	fragParams, _ := url.ParseQuery(parsed.Fragment)
	otp := fragParams.Get("otp")
	if otp == "" {
		otp = fragParams.Get("spacewave_bootstrap")
	}
	baseURL := &url.URL{Scheme: parsed.Scheme, Host: parsed.Host}

	// Exchange the bootstrap secret for the daemon's localhost capability token.
	var cookieValue string
	if otp != "" {
		bootReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL.String()+"/_spacewave/bootstrap", nil)
		if err != nil {
			return nil, errors.Wrap(err, "build daemon bootstrap request")
		}
		bootReq.Header.Set("X-Spacewave-Bootstrap", otp)
		resp, err := http.DefaultClient.Do(bootReq)
		if err != nil {
			return nil, errors.Wrap(err, "exchange daemon bootstrap secret")
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, errors.Wrap(readErr, "read daemon bootstrap response")
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, errors.Errorf("daemon bootstrap failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		cookieValue = strings.TrimSpace(string(body))
		for _, c := range resp.Cookies() {
			if c.Name == nativeWebCapabilityCookie && c.Value != "" {
				cookieValue = c.Value
				break
			}
		}
		if cookieValue == "" {
			return nil, errors.New("daemon bootstrap returned empty capability token")
		}
	}

	// Construct the reverse proxy injecting the daemon's cookie and same-origin header.
	p := &nativeWebDaemonProxy{
		le:          le,
		target:      baseURL,
		cookieValue: cookieValue,
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(baseURL)
			pr.Out.Host = baseURL.Host
			if cookieValue != "" {
				pr.Out.Header.Set("Cookie", nativeWebCapabilityCookie+"="+cookieValue)
			}
			if pr.In.Header.Get("Origin") != "" {
				pr.Out.Header.Set("Origin", baseURL.String())
			}
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			if req.Context().Err() != nil {
				return
			}
			le.WithError(err).WithField("path", req.URL.Path).Warn("daemon proxy request failed")
			http.Error(rw, "daemon proxy unavailable: "+err.Error(), http.StatusBadGateway)
		},
	}
	return p, nil
}

// ServeHTTP forwards req to the attached daemon web listener.
func (p *nativeWebDaemonProxy) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	p.proxy.ServeHTTP(rw, req)
}

// nativeWebServer serves the checkout's live-rebuilt frontend and routes
// Resource RPCs and daemon-hosted plugin assets to the native runtime.
type nativeWebServer struct {
	// rootCtx is the server lifetime context used to retain mounted assets.
	rootCtx context.Context
	// le is the logger.
	le *logrus.Entry
	// b is the local devtool bus holding checkout frontend manifests.
	b bus.Bus
	// bldrHTTP serves /b/ routes from the local devtool bus.
	bldrHTTP *web_runtime_http.Handler
	// localPlugins is the set of plugin IDs owned by the local checkout.
	localPlugins map[string]struct{}
	// localResources serves /_spacewave/resource in standalone native mode.
	localResources *srpc.HTTPServer
	// frontendService serves live Vite modules and HMR when standalone.
	frontendService *bldr_project_controller.FrontendService
	// frontendRPC serves Frontend.Watch/Send/Fetch over an SRPC WebSocket.
	frontendRPC *srpc.HTTPServer
	// daemonProxy forwards /_spacewave/resource and non-local plugin assets in attached mode.
	daemonProxy *nativeWebDaemonProxy
	// bcast guards retainedAssets and retainedReleases.
	bcast broadcast.Broadcast
	// retainedAssets is the latest resolved set of local frontend asset prefixes.
	retainedAssets *nativeWebAssets
	// retainedReleases releases all pinned asset mounts when the server closes.
	retainedReleases []func()
}

// newNativeWebServer builds the HTTP handler for native web dev mode.
func newNativeWebServer(
	rootCtx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	frontendPlugins []string,
	localResources *srpc.HTTPServer,
	frontendService *bldr_project_controller.FrontendService,
	frontendRPC *srpc.HTTPServer,
	daemonProxy *nativeWebDaemonProxy,
) *nativeWebServer {
	local := make(map[string]struct{}, len(frontendPlugins))
	for _, id := range frontendPlugins {
		local[id] = struct{}{}
	}
	return &nativeWebServer{
		rootCtx:         rootCtx,
		le:              le,
		b:               b,
		bldrHTTP:        web_runtime_http.NewHandler(le, b),
		localPlugins:    local,
		localResources:  localResources,
		frontendService: frontendService,
		frontendRPC:     frontendRPC,
		daemonProxy:     daemonProxy,
	}
}

// Close releases all pinned local frontend asset mounts.
func (s *nativeWebServer) Close() {
	// Drain all retained release callbacks under the lock.
	var releases []func()
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		releases = s.retainedReleases
		s.retainedReleases = nil
		s.retainedAssets = nil
	})
	for _, rel := range releases {
		rel()
	}
}

// currentAssets returns the latest resolved local frontend asset prefixes,
// resolving them on the first call.
func (s *nativeWebServer) currentAssets(ctx context.Context) (*nativeWebAssets, error) {
	var cached *nativeWebAssets
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		cached = s.retainedAssets
	})
	if cached != nil {
		return cached, nil
	}
	return s.refreshAssets(ctx)
}

// refreshAssets resolves the checkout's current frontend roots and makes them
// the latest set when they changed since the last resolve. Every set stays
// pinned for the server's lifetime, so a page booted from an older build can
// still fetch its chunks.
func (s *nativeWebServer) refreshAssets(ctx context.Context) (*nativeWebAssets, error) {
	// Resolve the roots the checkout's builds currently publish.
	assets, err := s.resolveLocalAssets(ctx)
	if err != nil {
		return nil, err
	}

	// Adopt them unless they match the latest set, keeping every pin.
	var latest *nativeWebAssets
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Unchanged roots keep the latest set and drop the new pin.
		if s.retainedAssets != nil && s.retainedAssets.sameRoots(assets) {
			latest = s.retainedAssets
			return
		}

		// Changed roots become the latest set; the older pins stay.
		s.retainedAssets = assets
		if assets.release != nil {
			s.retainedReleases = append(s.retainedReleases, assets.release)
		}
		latest = assets
		broadcast()
	})
	if latest != assets && assets.release != nil {
		assets.release()
	}
	return latest, nil
}

// ServeHTTP routes health, Resource RPC, local checkout frontend assets, and
// daemon-hosted plugin assets.
func (s *nativeWebServer) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	// Answer health checks immediately.
	rpath := req.URL.Path
	if rpath == "/_spacewave/health" {
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = rw.Write([]byte("ok\n"))
		return
	}

	// Route the Resource WebSocket to either the attached daemon or local native core.
	if rpath == nativeWebResourcePath {
		if s.daemonProxy != nil {
			s.daemonProxy.ServeHTTP(rw, req)
			return
		}
		if s.localResources != nil {
			s.localResources.ServeHTTP(rw, req)
			return
		}
		http.NotFound(rw, req)
		return
	}

	// Redirect /b/pkg/ requests to the local checkout's pinned package base.
	if pkgPath, ok := strings.CutPrefix(rpath, bldr_plugin.PluginWebPkgHttpPrefix); ok && pkgPath != "" {
		assets, err := s.currentAssets(req.Context())
		if err != nil {
			http.Error(rw, err.Error(), http.StatusServiceUnavailable)
			return
		}
		web_pkg_http.RedirectToPinnedBase(rw, req, assets.webPkgBase(pkgPath), pkgPath)
		return
	}

	// Serve /b/pa/ and /b/pd/ from the local checkout when the plugin is built
	// locally; otherwise forward to the attached daemon (e.g. glados-web in aperture).
	if strings.HasPrefix(rpath, bldr_plugin.PluginAssetsHttpPrefix) || strings.HasPrefix(rpath, bldr_plugin.PluginDistHttpPrefix) {
		if s.daemonProxy != nil && !s.isLocalArtifactPath(rpath) {
			s.daemonProxy.ServeHTTP(rw, req)
			return
		}
		s.bldrHTTP.ServeBldrHTTP(rw, req)
		return
	}

	// Route the live Frontend SRPC WebSocket and bootstrap assets when active.
	if s.frontendRPC != nil && rpath == nativeWebFrontendRPCPath {
		s.frontendRPC.ServeHTTP(rw, req)
		return
	}
	if s.frontendService != nil && strings.HasPrefix(rpath, "/bldr-dev/frontend-") {
		s.frontendService.ServeBootstrap(rw, req, "", "")
		return
	}

	// Serve /b/fe/ directly from the live Frontend service when active, or via bus.
	if strings.HasPrefix(rpath, "/b/fe/") {
		if s.frontendService != nil {
			s.frontendService.ServeHTTP(rw, req)
			return
		}
		s.bldrHTTP.ServeBldrHTTP(rw, req)
		return
	}

	// Forward /p/ plugin HTTP routes to the attached daemon or local bus.
	if strings.HasPrefix(rpath, "/p/") {
		if s.daemonProxy != nil {
			s.daemonProxy.ServeHTTP(rw, req)
			return
		}
		s.serveLocalPluginHTTP(rw, req)
		return
	}

	// Serve the SPA boot document for root and client-side routes.
	s.serveIndex(rw, req)
}

// isLocalArtifactPath reports whether a /b/pa/ or /b/pd/ path targets one of
// the local checkout's frontend plugins.
func (s *nativeWebServer) isLocalArtifactPath(rpath string) bool {
	// Strip the plugin assets or dist prefix and extract the plugin ID.
	rest, ok := strings.CutPrefix(rpath, bldr_plugin.PluginAssetsHttpPrefix)
	if !ok {
		rest, ok = strings.CutPrefix(rpath, bldr_plugin.PluginDistHttpPrefix)
	}
	if !ok {
		return false
	}

	// Check whether the parsed plugin ID belongs to the local checkout.
	artifactID, _, err := bldr_plugin.ParseHTTPPathPluginArtifact(rest)
	if err != nil {
		return false
	}
	pluginID, _, _ := bldr_plugin.ParsePluginArtifactID(artifactID, false)
	_, local := s.localPlugins[pluginID]
	return local
}

// serveLocalPluginHTTP resolves a /p/{plugin-id}/... handler on the local bus.
func (s *nativeWebServer) serveLocalPluginHTTP(rw http.ResponseWriter, req *http.Request) {
	// Parse and strip /p/{plugin-id} before dispatching to the loaded plugin.
	pluginID, suffix, err := bldr_plugin.ParseHTTPPathPluginID(req.URL.Path[len(bldr_plugin.PluginHttpPrefix):])
	if err != nil {
		http.Error(rw, "bldr: invalid plugin id: "+err.Error(), http.StatusNotFound)
		return
	}
	if suffix == "" {
		suffix = "/"
	}
	pluginReq := req.Clone(req.Context())
	pluginReq.URL.Path = suffix
	pluginReq.URL.RawPath = ""

	// Load the target plugin's RPC client on the devtool bus.
	ctx := pluginReq.Context()
	rpcClient, rpcClientRef, err := bldr_plugin.ExPluginLoadWaitClient(ctx, s.b, pluginID, nil)
	if err != nil {
		http.Error(rw, "bldr: load plugin failed: "+pluginID+": "+err.Error(), http.StatusInternalServerError)
		return
	}
	if rpcClient == nil {
		http.Error(rw, "bldr: plugin not found: "+pluginID, http.StatusNotFound)
		return
	}
	defer rpcClientRef.Release()

	// Forward the rewritten HTTP request through the plugin's FetchService RPC.
	fetchClient := web_fetch.NewSRPCFetchServiceClient(rpcClient)
	err = web_fetch.Fetch(ctx, fetchClient.Fetch, pluginReq, rw)
	if err != nil && !errors.Is(err, context.Canceled) {
		http.Error(rw, "bldr: plugin request failed: "+pluginID+": "+err.Error(), http.StatusInternalServerError)
	}
}

// serveIndex resolves the current checkout frontend roots and renders the HTML
// document that boots renderBoundApp over /_spacewave/resource.
func (s *nativeWebServer) serveIndex(rw http.ResponseWriter, req *http.Request) {
	// Resolve the current frontend manifest roots for this checkout, so a
	// reload boots the latest build.
	assets, err := s.refreshAssets(req.Context())
	if err != nil {
		http.Error(rw, "native web frontend not ready: "+err.Error(), http.StatusServiceUnavailable)
		return
	}

	// Render the live frontend boot document when standalone frontend dev is active.
	var html []byte
	if s.frontendService != nil {
		liveImports, err := s.frontendService.WebPkgImports(req.Context())
		if err != nil {
			s.le.WithError(err).Warn("native web live frontend imports unavailable; falling back to snapshot")
			html = renderNativeWebIndex(assets.appFrontendPath, assets.webPkgBasePath, assets.pkgBases, nativeWebResourcePath)
		} else {
			html = renderNativeWebLiveIndex(assets.webPkgBasePath, assets.pkgBases, liveImports, nativeWebResourcePath, nativeWebFrontendRPCPath)
		}
	} else {
		html = renderNativeWebIndex(assets.appFrontendPath, assets.webPkgBasePath, assets.pkgBases, nativeWebResourcePath)
	}
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = rw.Write(html)
}

// nativeWebAssets holds the resolved local checkout asset prefixes for one request.
type nativeWebAssets struct {
	// appFrontendPath is the local spacewave-app frontend prefix.
	appFrontendPath string
	// webPkgBasePath is the primary spacewave-web package prefix.
	webPkgBasePath string
	// pkgBases maps each package ID to its owning local plugin's package prefix.
	pkgBases map[string]string
	// release frees any temporary directive references held during resolution.
	release func()
}

// sameRoots reports whether a and b point at the same frontend builds.
func (a *nativeWebAssets) sameRoots(b *nativeWebAssets) bool {
	return a.appFrontendPath == b.appFrontendPath &&
		a.webPkgBasePath == b.webPkgBasePath &&
		maps.Equal(a.pkgBases, b.pkgBases)
}

// webPkgBase returns the pinned local base URL for pkgPath.
func (a *nativeWebAssets) webPkgBase(pkgPath string) string {
	pkgID, rest, _ := strings.Cut(pkgPath, "/")
	if strings.HasPrefix(pkgID, "@") {
		name, _, _ := strings.Cut(rest, "/")
		pkgID += "/" + name
	}
	if base, ok := a.pkgBases[pkgID]; ok {
		return base
	}
	return a.webPkgBasePath
}

// resolveLocalAssets mounts the current checkout's frontend manifests and
// computes their pinned asset prefixes.
func (s *nativeWebServer) resolveLocalAssets(ctx context.Context) (*nativeWebAssets, error) {
	// Load the current asset roots for each local frontend plugin.
	var refs []directive.Reference
	release := func() {
		for _, ref := range refs {
			ref.Release()
		}
	}
	pluginOrder := []string{nativeWebAppPluginID, nativeWebPkgPluginID, nativeWebCodePluginID}
	artifacts := make(map[string]string, len(pluginOrder))
	for _, pluginID := range pluginOrder {
		if _, ok := s.localPlugins[pluginID]; !ok {
			continue
		}
		root, _, ref, err := bus.ExecWaitValue[string](ctx, s.b, bldr_plugin.NewLoadPluginAssets(pluginID), nil, nil, nil)
		if err != nil {
			release()
			return nil, errors.Wrapf(err, "load %s assets", pluginID)
		}
		refs = append(refs, ref)
		_, _, pinnedRef, err := bus.ExecWaitValue[string](ctx, s.b, bldr_plugin.NewLoadPluginAssetsAtManifest(pluginID, "", root), nil, nil, nil)
		if err != nil {
			release()
			return nil, errors.Wrapf(err, "pin %s assets", pluginID)
		}
		refs = append(refs, pinnedRef)
		artifacts[pluginID] = bldr_plugin.PluginArtifactID(pluginID, root)
	}
	if artifacts[nativeWebAppPluginID] == "" {
		release()
		return nil, errors.New("spacewave-app manifest not found in project")
	}

	// Build the package map across spacewave-web and spacewave-code.
	assets := &nativeWebAssets{
		appFrontendPath: bldr_plugin.PluginAssetsHttpPrefix + artifacts[nativeWebAppPluginID] + "/v/b/fe/",
		pkgBases:        make(map[string]string),
		release:         release,
	}
	for _, pluginID := range []string{nativeWebPkgPluginID, nativeWebCodePluginID} {
		artifactID := artifacts[pluginID]
		if artifactID == "" {
			continue
		}
		base := bldr_plugin.PluginAssetsHttpPrefix + artifactID + "/" + bldr_plugin.PluginAssetsWebPkgsDir + "/"
		if pluginID == nativeWebPkgPluginID {
			assets.webPkgBasePath = base
		}
		pkgIDs, err := listNativeWebPkgIDs(ctx, s.b, artifactID)
		if err != nil {
			release()
			return nil, errors.Wrapf(err, "list %s web packages", pluginID)
		}
		for _, pkgID := range pkgIDs {
			if _, ok := assets.pkgBases[pkgID]; !ok {
				assets.pkgBases[pkgID] = base
			}
		}
	}
	return assets, nil
}

// listNativeWebPkgIDs lists the web package IDs present in artifactID's assets.
func listNativeWebPkgIDs(ctx context.Context, b bus.Bus, artifactID string) ([]string, error) {
	// Open the plugin's mounted assets filesystem.
	access, accessRef, err := unixfs_access.ExAccessUnixFS(ctx, b, bldr_plugin.PluginAssetsFsId(artifactID), true, nil)
	if err != nil {
		return nil, err
	}
	if accessRef == nil {
		return nil, errors.Wrap(unixfs_errors.ErrFsNotFound, artifactID)
	}
	defer accessRef.Release()
	handle, releaseHandle, err := access(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()
	fsys := unixfs_iofs.NewFS(ctx, handle)

	// Enumerate top-level packages and scoped packages under web-pkgs.
	entries, err := fs.ReadDir(fsys, bldr_plugin.PluginAssetsWebPkgsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pkgIDs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "@") {
			pkgIDs = append(pkgIDs, name)
			continue
		}
		scoped, err := fs.ReadDir(fsys, path.Join(bldr_plugin.PluginAssetsWebPkgsDir, name))
		if err != nil {
			return nil, err
		}
		for _, pkg := range scoped {
			if pkg.IsDir() {
				pkgIDs = append(pkgIDs, name+"/"+pkg.Name())
			}
		}
	}
	return pkgIDs, nil
}

// renderNativeWebIndex builds the HTML page that unregisters any stale service
// worker, installs the local checkout's import map, loads app/App.tsx from the
// checkout's Vite manifest, and mounts renderBoundApp over resourcePath.
func renderNativeWebIndex(appFrontendPath, webPkgBasePath string, pkgBases map[string]string, resourcePath string) []byte {
	// Build the import map pointing shared and emitted packages at local assets.
	var importMapScript string
	if webPkgBasePath != "" {
		imports := web_pkg_external.BldrDistImportMap(webPkgBasePath)
		imports["bldr-web-pkg/"] = webPkgBasePath
		for pkgID, base := range pkgBases {
			if base != webPkgBasePath {
				imports["bldr-web-pkg/"+pkgID+"/"] = base + pkgID + "/"
			}
		}
		importMapScript = `<script type="importmap">` + web_entrypoint_index.ImportMap{Imports: imports}.String() + `</script>`
	}

	// Emit the HTML document that unregisters stale service workers and mounts renderBoundApp.
	return []byte(`<!doctype html>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="darkreader-lock">
<title>Spacewave (native dev)</title>
` + importMapScript + `
<div id="bldr-root" role="main"></div>
<script type="module">
function setBootFailure(message) {
  const root = document.getElementById('bldr-root') || document.body;
  if (root) root.textContent = message;
}
if (navigator.serviceWorker) {
  const registrations = await navigator.serviceWorker.getRegistrations();
  await Promise.all(registrations.map((registration) => registration.unregister()));
  if (navigator.serviceWorker.controller) {
    location.reload();
    await new Promise(() => {});
  }
}
const appBase = ` + quoteNativeWebScriptString(appFrontendPath) + `;
const manifestResp = await fetch(appBase + '.vite/manifest.json');
if (!manifestResp.ok) {
  setBootFailure('Spacewave app manifest failed: ' + manifestResp.status);
  throw new Error('Spacewave app manifest failed');
}
const manifest = await manifestResp.json();
const seen = new Set();
const addStyles = (key) => {
  const entry = manifest[key];
  if (!entry || seen.has(key)) return;
  seen.add(key);
  for (const href of entry.css ?? []) {
    const link = document.createElement('link');
    link.rel = 'stylesheet';
    link.href = appBase + href;
    document.head.append(link);
  }
  for (const dep of entry.imports ?? []) addStyles(dep);
};
const entryKey = manifest['app/render-bound-app.tsx'] ? 'app/render-bound-app.tsx' : 'app/App.tsx';
addStyles(entryKey);
const app = await import(appBase + manifest[entryKey].file);
app.renderBoundApp(document.getElementById('bldr-root'), ` + quoteNativeWebScriptString(resourcePath) + `);
</script>`)
}

// renderNativeWebLiveIndex builds the HTML page for standalone native web dev
// mode using the live Vite graph over /b/fe/ and HMR over frontendRPCPath.
func renderNativeWebLiveIndex(
	webPkgBasePath string,
	pkgBases map[string]string,
	liveImports map[string]string,
	resourcePath string,
	frontendRPCPath string,
) []byte {
	// Merge the static package bases with the live compiler's source package shims.
	var importMapScript string
	if webPkgBasePath != "" {
		imports := web_pkg_external.BldrDistImportMap(webPkgBasePath)
		imports["bldr-web-pkg/"] = webPkgBasePath
		for pkgID, base := range pkgBases {
			if base != webPkgBasePath {
				imports["bldr-web-pkg/"+pkgID+"/"] = base + pkgID + "/"
			}
		}
		maps.Copy(imports, liveImports)
		importMapScript = `<script type="importmap">` + web_entrypoint_index.ImportMap{Imports: imports}.String() + `</script>`
	}

	// Emit the HTML document that loads the refresh preamble, connects
	// FrontendResource over the SRPC WebSocket, and mounts the live app wrapper.
	return []byte(`<!doctype html>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="darkreader-lock">
<title>Spacewave (native dev)</title>
` + importMapScript + `
<div id="bldr-root" role="main"></div>
<script type="module">
import '/b/fe/__bldr-bootstrap/refresh.mjs';
import { Client as SRPCClient, buildWebSocketStream } from 'starpc';
import { FrontendClient, FrontendResource, isViewHandle } from '@aptre/bldr';

if (navigator.serviceWorker) {
  const registrations = await navigator.serviceWorker.getRegistrations();
  await Promise.all(registrations.map((registration) => registration.unregister()));
  if (navigator.serviceWorker.controller) {
    location.reload();
    await new Promise(() => {});
  }
}

const rpcUrl = new URL(` + quoteNativeWebScriptString(frontendRPCPath) + `, location.href);
rpcUrl.protocol = rpcUrl.protocol === 'https:' ? 'wss:' : 'ws:';
const srpcClient = new SRPCClient(buildWebSocketStream(rpcUrl.href));
const frontend = new FrontendResource(new FrontendClient(srpcClient));
const entryUrl = await frontend.resolve('app/render-bound-app.tsx');
const mod = await import(entryUrl);
const root = document.getElementById('bldr-root');
const mount = (ns) => {
  if (ns && typeof ns.renderBoundApp === 'function') {
    ns.renderBoundApp(root, ` + quoteNativeWebScriptString(resourcePath) + `);
  }
};
if (mod && isViewHandle(mod.default)) {
  mount(mod.default.getNamespace());
  mod.default.subscribe(() => mount(mod.default.getNamespace()));
} else {
  mount(mod);
}
</script>`)
}

// quoteNativeWebScriptString escapes HTML delimiters inside an inline JS string literal.
func quoteNativeWebScriptString(value string) string {
	// Quote the string and escape HTML-breaking characters for inline scripts.
	quoted := strconv.Quote(value)
	quoted = strings.ReplaceAll(quoted, "<", `\u003c`)
	quoted = strings.ReplaceAll(quoted, ">", `\u003e`)
	quoted = strings.ReplaceAll(quoted, "&", `\u0026`)
	return quoted
}
