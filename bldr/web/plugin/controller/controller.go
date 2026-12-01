package bldr_web_plugin_controller

import (
	"context"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_forward_rpc_service "github.com/s4wave/spacewave/bldr/plugin/forward-rpc-service"
	plugin_handle_web_view "github.com/s4wave/spacewave/bldr/plugin/handle-web-view"
	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
	web_pkg_fs_controller "github.com/s4wave/spacewave/bldr/web/pkg/fs/controller"
	web_pkg_rpc "github.com/s4wave/spacewave/bldr/web/pkg/rpc"
	web_pkg_rpc_client "github.com/s4wave/spacewave/bldr/web/pkg/rpc/client"
	bldr_web_plugin "github.com/s4wave/spacewave/bldr/web/plugin"
	web_view "github.com/s4wave/spacewave/bldr/web/view"
	web_view_handler "github.com/s4wave/spacewave/bldr/web/view/handler"
	web_view_handler_controller "github.com/s4wave/spacewave/bldr/web/view/handler/controller"
	web_view_server "github.com/s4wave/spacewave/bldr/web/view/server"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// ControllerID is the controller ID.
const ControllerID = "bldr/web/plugin/controller"

// slowAssetBinding is the duration past which a handler asset binding step is
// reported. Each step normally completes in milliseconds.
const slowAssetBinding = 2 * time.Second

// Version is the version of this controller.
var Version = controller.MustParseVersion("0.0.1")

// Controller manages running the web plugin.
// Serves the WebPlugin RPC service.
type Controller struct {
	// le is the root logger.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus
	// conf is the config.
	conf *Config
	// mux is the rpc mux for the WebPlugin RPC service.
	mux srpc.Mux
}

// NewController constructs a new controller.
func NewController(
	le *logrus.Entry,
	bus bus.Bus,
	conf *Config,
) *Controller {
	// Construct the plugin-local service registry.
	mux := srpc.NewMux()
	ctrl := &Controller{
		le:   le,
		bus:  bus,
		conf: conf,
		mux:  mux,
	}

	// Register the plugin routing and desktop services on the same RPC boundary.
	_ = mux.Register(bldr_web_plugin.NewSRPCWebPluginHandler(ctrl, ctrl.GetServiceID()))
	_ = web_view.SRPCRegisterAccessWebViews(mux, web_view_server.NewAccessWebViewsViaBus(le, bus))
	return ctrl
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"web plugin controller",
	)
}

// Execute executes the controller.
// Returning nil ends execution.
func (c *Controller) Execute(ctx context.Context) (rerr error) {
	return nil
}

// GetServiceID returns the ServiceID the controller will respond to.
func (c *Controller) GetServiceID() string {
	serviceID := c.conf.GetServiceId()
	if serviceID == "" {
		serviceID = bldr_web_plugin.SRPCWebPluginServiceID
	}
	return serviceID
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(
	ctx context.Context,
	inst directive.Instance,
) ([]directive.Resolver, error) {
	switch d := inst.GetDirective().(type) {
	case bifrost_rpc.LookupRpcService:
		serviceID := d.LookupRpcServiceID()
		if serviceID == c.GetServiceID() || serviceID == web_view.SRPCAccessWebViewsServiceID {
			return directive.R(bifrost_rpc.NewLookupRpcServiceResolver(c), nil)
		}
	}
	return nil, nil
}

// InvokeMethod invokes the method matching the service & method ID.
// Returns false, nil if not found.
// If service string is empty, ignore it.
func (c *Controller) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	return c.mux.InvokeMethod(serviceID, methodID, strm)
}

// OpenOrFocusDesktop forwards one desktop request to the plugin's Electron
// controller and returns only after its main process acknowledges the operation.
func (c *Controller) OpenOrFocusDesktop(
	ctx context.Context,
	req *bldr_web_plugin.OpenOrFocusDesktopRequest,
) (*bldr_web_plugin.OpenOrFocusDesktopResponse, error) {
	// Resolve Electron capability without starting a second plugin or runtime.
	desktop, _, ref, err := bldr_web_plugin.ExLookupDesktop(ctx, c.bus)
	if err != nil {
		return nil, err
	}
	if desktop == nil {
		return nil, errors.New("desktop Electron capability unavailable; install a native desktop web plugin artifact")
	}
	defer ref.Release()

	// Return the Electron owner's acknowledgement and shell identity.
	generation, err := desktop.OpenOrFocusMainWindow(ctx, req)
	if err != nil {
		return nil, err
	}
	return &bldr_web_plugin.OpenOrFocusDesktopResponse{Generation: generation}, nil
}

// WatchDesktopPresence reports one Electron shell generation's current state
// and completes after that generation ends, even if a newer shell opens.
func (c *Controller) WatchDesktopPresence(
	req *bldr_web_plugin.WatchDesktopPresenceRequest,
	strm bldr_web_plugin.SRPCWebPlugin_WatchDesktopPresenceStream,
) error {
	// Require the generation returned by a successful open request.
	if req.GetGeneration() == 0 {
		return errors.New("desktop generation is required")
	}

	// Resolve the Electron owner and snapshot that exact shell lifetime.
	desktop, _, ref, err := bldr_web_plugin.ExLookupDesktop(strm.Context(), c.bus)
	if err != nil {
		return err
	}
	if desktop == nil {
		return errors.New("desktop Electron capability unavailable; install a native desktop web plugin artifact")
	}
	defer ref.Release()
	presence := desktop.DesktopPresence(req.GetGeneration())
	if presence == nil {
		return strm.Send(&bldr_web_plugin.WatchDesktopPresenceResponse{
			State: bldr_web_plugin.DesktopPresenceState_DESKTOP_PRESENCE_STATE_ENDED,
		})
	}

	// Forward the owner's current state and completion without inferring an exit.
	var previous *bldr_web_plugin.WatchDesktopPresenceResponse
	for {
		state, err := presence.WaitValueChange(strm.Context(), previous, nil)
		if err != nil {
			return err
		}
		if err := strm.Send(state); err != nil {
			return err
		}
		if state.GetState() == bldr_web_plugin.DesktopPresenceState_DESKTOP_PRESENCE_STATE_ENDED {
			return nil
		}
		previous = state
	}
}

// WaitDesktopExit waits for the Electron owner's terminal state for one shell
// generation. A late caller receives the retained terminal result.
func (c *Controller) WaitDesktopExit(
	ctx context.Context,
	req *bldr_web_plugin.WatchDesktopPresenceRequest,
) (*bldr_web_plugin.WatchDesktopPresenceResponse, error) {
	// Require the generation acknowledged by the Electron owner.
	if req.GetGeneration() == 0 {
		return nil, errors.New("desktop generation is required")
	}

	// Resolve the owner and keep its generation container alive for this wait.
	desktop, _, ref, err := bldr_web_plugin.ExLookupDesktop(ctx, c.bus)
	if err != nil {
		return nil, err
	}
	if desktop == nil {
		return nil, errors.New("desktop Electron capability unavailable; install a native desktop web plugin artifact")
	}
	defer ref.Release()
	presence := desktop.DesktopPresence(req.GetGeneration())
	if presence == nil {
		return &bldr_web_plugin.WatchDesktopPresenceResponse{State: bldr_web_plugin.DesktopPresenceState_DESKTOP_PRESENCE_STATE_ENDED}, nil
	}

	// Read the retained terminal value, or wait for the owner's state change.
	return presence.WaitValueWithValidator(ctx, func(state *bldr_web_plugin.WatchDesktopPresenceResponse) (bool, error) {
		return state.GetState() == bldr_web_plugin.DesktopPresenceState_DESKTOP_PRESENCE_STATE_ENDED, nil
	}, nil)
}

// HandleWebViewViaPlugin starts a controller to forward web views to a plugin RPC.
func (c *Controller) HandleWebViewViaPlugin(
	req *bldr_web_plugin.HandleWebViewViaPluginRequest,
	strm bldr_web_plugin.SRPCWebPlugin_HandleWebViewViaPluginStream,
) error {
	// Validate the plugin routing request before constructing its controller.
	if err := req.Validate(); err != nil {
		return err
	}

	// Build and validate the plugin web-view routing configuration.
	conf := &plugin_handle_web_view.Config{
		PluginId:    req.GetHandlePluginId(),
		WebViewIdRe: req.GetWebViewIdRe(),
	}
	if err := conf.Validate(); err != nil {
		return err
	}

	// Attach the web-view routing controller and acknowledge readiness on the stream.
	ctrl := plugin_handle_web_view.NewController(c.le, c.bus, conf)
	sendReady := func() error {
		return strm.Send(&bldr_web_plugin.HandleWebViewViaPluginResponse{
			Body: &bldr_web_plugin.HandleWebViewViaPluginResponse_Ready{Ready: true},
		})
	}
	return c.addControllerSendReadyAndWait(strm.Context(), ctrl, sendReady)
}

// HandleWebPkgViaPlugin starts a controller to forward web pkgs to a plugin RPC.
func (c *Controller) HandleWebPkgViaPlugin(
	req *bldr_web_plugin.HandleWebPkgViaPluginRequest,
	strm bldr_web_plugin.SRPCWebPlugin_HandleWebPkgViaPluginStream,
) error {
	// Validate the plugin routing request before constructing its controller.
	if err := req.Validate(); err != nil {
		return err
	}

	// Build and validate the plugin web-package RPC configuration.
	conf := &web_pkg_rpc_client.Config{
		ServiceIdPrefix: path.Join(
			bldr_plugin.PluginServiceIDPrefix,
			req.GetHandlePluginId(),
			web_pkg_rpc.SRPCAccessWebPkgServiceID,
		),
		ClientId:         "bldr/web/plugin",
		WebPkgIdRe:       req.GetWebPkgIdRe(),
		WebPkgIdPrefixes: req.GetWebPkgIdPrefixes(),
		WebPkgIdList:     req.GetWebPkgIdList(),
	}
	if err := conf.Validate(); err != nil {
		return err
	}

	// Construct the plugin web-package RPC controller.
	ctrl, err := web_pkg_rpc_client.NewController(c.le, c.bus, conf)
	if err != nil {
		return err
	}

	// Acknowledge the routing controller and keep it attached until the stream ends.
	sendReady := func() error {
		return strm.Send(&bldr_web_plugin.HandleWebPkgViaPluginResponse{
			Body: &bldr_web_plugin.HandleWebPkgViaPluginResponse_Ready{Ready: true},
		})
	}
	return c.addControllerSendReadyAndWait(strm.Context(), ctrl, sendReady)
}

// HandleRpcViaPlugin starts a controller to forward rpcs to a plugin.
func (c *Controller) HandleRpcViaPlugin(
	req *bldr_web_plugin.HandleRpcViaPluginRequest,
	strm bldr_web_plugin.SRPCWebPlugin_HandleRpcViaPluginStream,
) error {
	// Validate the plugin routing request before constructing its controller.
	if err := req.Validate(); err != nil {
		return err
	}

	// Build and validate the plugin RPC forwarding configuration.
	conf := &plugin_forward_rpc_service.Config{
		PluginId:    req.GetHandlePluginId(),
		ServiceIdRe: req.GetServiceIdRe(),
		ServerIdRe:  req.GetServerIdRe(),
		Backoff:     req.GetBackoff(),
	}
	if err := conf.Validate(); err != nil {
		return err
	}

	// Construct the RPC forwarding controller for the stream lifetime.
	ctx := strm.Context()
	ctrl := NewRpcForwarder(c.le, c.bus, conf)

	// Acknowledge the routing controller and keep it attached until the stream ends.
	sendReady := func() error {
		return strm.Send(&bldr_web_plugin.HandleRpcViaPluginResponse{
			Body: &bldr_web_plugin.HandleRpcViaPluginResponse_Ready{Ready: true},
		})
	}
	return c.addControllerSendReadyAndWait(ctx, ctrl, sendReady)
}

// HandleWebViewViaHandlers configures web view handlers with filtering.
func (c *Controller) HandleWebViewViaHandlers(
	req *bldr_web_plugin.HandleWebViewViaHandlersRequest,
	strm bldr_web_plugin.SRPCWebPlugin_HandleWebViewViaHandlersStream,
) error {
	// Validate the plugin routing request before constructing its controller.
	if err := req.Validate(); err != nil {
		return err
	}
	c.le.WithField("handlers", len(req.GetConfig().GetHandlers())).
		Debug("handling web view handlers request")

	// Bind the handlers' URLs to files that stay mounted while they are attached.
	handlers := req.GetConfig().CloneVT()
	releaseAssets, err := c.bindHandlerAssets(strm.Context(), handlers)
	if err != nil {
		return err
	}
	defer releaseAssets()

	// Add a new WebViewHandlers controller.
	conf := &web_view_handler_controller.Config{Handlers: handlers}
	ctrl, err := web_view_handler_controller.NewControllerWithConfig(c.le, conf)
	if err != nil {
		return err
	}

	// Acknowledge the routing controller and keep it attached until the stream ends.
	sendReady := func() error {
		// Report web-view handler readiness to the plugin client.
		c.le.Debug("sending web view handlers ready")
		return strm.Send(&bldr_web_plugin.HandleWebViewViaHandlersResponse{
			Body: &bldr_web_plugin.HandleWebViewViaHandlersResponse_Ready{Ready: true},
		})
	}
	return c.addControllerSendReadyAndWait(strm.Context(), ctrl, sendReady)
}

// bindHandlerAssets resolves the shared package prefixes the handlers leave
// empty and mounts the immutable plugin files their URLs select. A document
// loads those files after this call returns, and the plugin host mounts a
// pinned manifest only while an open filesystem handle holds its files, so the
// caller keeps the returned release until the handlers detach.
//
// Each lookup may wait for its provider plugin to start and each mount reads
// its manifest's files, so the independent lookups run concurrently, as do the
// mounts. The lookups and mounts share the caller's context because the
// returned handles stay bound to the context that opened them.
func (c *Controller) bindHandlerAssets(ctx context.Context, handlers *web_view_handler.WebViewHandlersConfig) (func(), error) {
	// Resolve each empty package prefix once, however many handlers share it.
	var ids []string
	basePaths := make(map[string]string)
	for _, handler := range handlers.GetHandlers() {
		for id, basePath := range handler.GetSetRenderMode().GetWebPkgPaths() {
			if _, ok := basePaths[id]; !ok && basePath == "" {
				basePaths[id] = ""
				ids = append(ids, id)
			}
		}
	}
	paths, releaseLookups, err := c.lookupWebPkgPaths(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		basePaths[id] = paths[i]
	}

	// Collect each URL a handler publishes, filling the resolved prefixes.
	var urls []string
	for _, handler := range handlers.GetHandlers() {
		render := handler.GetSetRenderMode()
		for id, basePath := range render.GetWebPkgPaths() {
			if basePath == "" {
				basePath = basePaths[id]
				render.WebPkgPaths[id] = basePath
			}
			urls = append(urls, basePath)
		}
		urls = append(urls, render.GetScriptPath())
		for _, link := range handler.GetSetHtmlLinks().GetSetLinks() {
			urls = append(urls, link.GetHref())
		}
	}

	// Select each pinned manifest the URLs select, once.
	var artifactIDs []string
	held := make(map[string]struct{})
	for _, url := range urls {
		pluginPath, ok := strings.CutPrefix(url, bldr_plugin.PluginAssetsHttpPrefix)
		if !ok {
			continue
		}
		artifactID, _, err := bldr_plugin.ParseHTTPPathPluginArtifact(pluginPath)
		if err != nil {
			releaseLookups()
			return nil, err
		}
		if _, ok := held[artifactID]; ok || !strings.Contains(artifactID, "/manifest/") {
			continue
		}
		held[artifactID] = struct{}{}
		artifactIDs = append(artifactIDs, artifactID)
	}

	// Mount the selected manifests' files.
	releaseMounts, err := c.mountPluginAssets(ctx, artifactIDs)
	if err != nil {
		releaseLookups()
		return nil, err
	}
	return func() {
		releaseMounts()
		releaseLookups()
	}, nil
}

// lookupWebPkgPaths resolves the asset base path of each package in ids
// concurrently and returns them in the order of ids. The release function
// drops every lookup. The caller holds the release function while the paths
// are served.
func (c *Controller) lookupWebPkgPaths(ctx context.Context, ids []string) ([]string, func(), error) {
	// Look up every package, keeping each reference by index.
	paths := make([]string, len(ids))
	refs := make([]directive.Reference, len(ids))
	var eg errgroup.Group
	for i, id := range ids {
		eg.Go(func() error {
			// Wait for the package's provider to serve it.
			start := time.Now()
			pkg, _, ref, err := web_pkg.ExLookupWebPkg(ctx, c.bus, false, id)
			if err != nil {
				return err
			}
			refs[i] = ref
			c.logSlowAssetBinding("lookup-web-pkg", id, start)

			// Read the package's asset base path.
			start = time.Now()
			info, err := pkg.GetInfo(ctx)
			if err != nil {
				return err
			}
			c.logSlowAssetBinding("web-pkg-info", id, start)
			paths[i] = info.GetAssetBasePath()
			return nil
		})
	}
	err := eg.Wait()

	// Release every reference together, including those of a failed lookup.
	release := func() {
		for _, ref := range refs {
			if ref != nil {
				ref.Release()
			}
		}
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return paths, release, nil
}

// mountPluginAssets opens the assets filesystem of each pinned plugin artifact
// concurrently and keeps it mounted and published until the returned release,
// including after the execution that first published it ends.
func (c *Controller) mountPluginAssets(ctx context.Context, artifactIDs []string) (func(), error) {
	// Open every filesystem, keeping each release by index.
	releases := make([]func(), len(artifactIDs))
	var eg errgroup.Group
	for i, artifactID := range artifactIDs {
		eg.Go(func() error {
			// Keep the artifact's files published.
			releasePublished, err := c.retainPluginAssets(ctx, artifactID)
			if err != nil {
				return err
			}

			// Open the artifact's assets filesystem.
			start := time.Now()
			access := unixfs_access.NewAccessUnixFSViaBusFunc(c.bus, bldr_plugin.PluginAssetsFsId(artifactID), false)
			files, releaseFiles, err := access(ctx, nil)
			if err != nil {
				releasePublished()
				return err
			}
			releases[i] = func() {
				releaseFiles()
				releasePublished()
			}
			c.logSlowAssetBinding("access-plugin-assets", artifactID, start)

			// The filesystem client opens its event stream on first use, and
			// the plugin host keeps the files mounted while that stream is open.
			start = time.Now()
			if _, err := files.GetNodeType(ctx); err != nil {
				return err
			}
			c.logSlowAssetBinding("mount-plugin-assets", artifactID, start)
			return nil
		})
	}
	err := eg.Wait()

	// Release every mount together, including those of a failed mount.
	release := func() {
		for _, release := range releases {
			if release != nil {
				release()
			}
		}
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// retainPluginAssets keeps the files of the pinned artifactID published until
// the returned release. A document keeps the URLs it bound for its lifetime,
// so the files must outlive the execution that published them.
//
// While the execution of the artifact's manifest root publishes its files, the
// retained AccessUnixFS reference costs nothing more. Once that execution ends,
// as when a rebuild or update selects a new root, the exact manifest is
// mounted again. A plugin bus resolves the access through the plugin host,
// which pins the manifest itself, so its value is never released here.
func (c *Controller) retainPluginAssets(ctx context.Context, artifactID string) (func(), error) {
	// Select the exact manifest the artifact names.
	pluginID, manifestRoot, err := bldr_plugin.ParsePluginArtifactID(artifactID, false)
	if err != nil {
		return nil, err
	}

	// Retain the files a current execution publishes, noting their release.
	holdCtx, cancel := context.WithCancel(ctx)
	lost := make(chan struct{})
	markLost := sync.OnceFunc(func() { close(lost) })
	_, filesRef, err := unixfs_access.ExAccessUnixFS(holdCtx, c.bus, bldr_plugin.PluginAssetsFsId(artifactID), true, markLost)
	if err != nil {
		cancel()
		return nil, err
	}
	if filesRef == nil {
		markLost()
	}

	// Pin the manifest off the bus, since the dispose callback runs on it.
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.pinPluginAssetsWhenLost(holdCtx, lost, pluginID, manifestRoot)
	}()
	return func() {
		cancel()
		<-done
		if filesRef != nil {
			filesRef.Release()
		}
	}, nil
}

// pinPluginAssetsWhenLost waits for lost to close and then mounts the files of
// pluginID at manifestRoot until ctx ends.
func (c *Controller) pinPluginAssetsWhenLost(ctx context.Context, lost <-chan struct{}, pluginID, manifestRoot string) {
	// Wait for the published files to go.
	select {
	case <-ctx.Done():
		return
	case <-lost:
	}

	// Mount the exact manifest until the binding ends.
	le := c.le.WithField("plugin-id", pluginID).WithField("manifest-root", manifestRoot)
	le.Debug("pinning plugin assets after their execution ended")
	_, pinRef, err := c.bus.AddDirective(ctx, bldr_plugin.NewLoadPluginAssetsAtManifest(pluginID, manifestRoot), nil)
	if err != nil {
		le.WithError(err).Warn("unable to pin plugin assets")
		return
	}
	<-ctx.Done()
	pinRef.Release()
}

// logSlowAssetBinding reports a binding step that held the document past
// slowAssetBinding.
func (c *Controller) logSlowAssetBinding(step, id string, start time.Time) {
	if dur := time.Since(start); dur > slowAssetBinding {
		c.le.WithField("step", step).WithField("id", id).WithField("dur", dur.String()).
			Warn("slow web view handler asset binding")
	}
}

// HandleWebPkgsViaPluginAssets configures serving web pkgs via a plugin assets fs.
func (c *Controller) HandleWebPkgsViaPluginAssets(
	req *bldr_web_plugin.HandleWebPkgsViaPluginAssetsRequest,
	strm bldr_web_plugin.SRPCWebPlugin_HandleWebPkgsViaPluginAssetsStream,
) error {
	// Validate the plugin routing request before constructing its controller.
	if err := req.Validate(); err != nil {
		return err
	}

	// Construct the web-package controller backed by the plugin assets filesystem.
	ctrl, err := web_pkg_fs_controller.NewController(c.le, c.bus, &web_pkg_fs_controller.Config{
		UnixfsId:     bldr_plugin.PluginAssetsFsId(req.GetHandlePluginId()),
		UnixfsPrefix: req.GetWebPkgsPath(),
		WebPkgIdList: req.GetWebPkgIdList(),
	})
	if err != nil {
		return err
	}

	// Acknowledge the routing controller and keep it attached until the stream ends.
	sendReady := func() error {
		return strm.Send(&bldr_web_plugin.HandleWebPkgsViaPluginAssetsResponse{
			Body: &bldr_web_plugin.HandleWebPkgsViaPluginAssetsResponse_Ready{Ready: true},
		})
	}
	return c.addControllerSendReadyAndWait(strm.Context(), ctrl, sendReady)
}

// addControllerSendReadyAndWait adds a controller, sends ready, and waits for
// context cancellation or controller failure.
// Returning nil from Execute means the controller did no active work.
// The handler remains attached until the stream closes.
// Returns the exit error or context.Canceled if the context was cancelled.
func (c *Controller) addControllerSendReadyAndWait(ctx context.Context, ctrl controller.Controller, sendReady func() error) error {
	// Attach the routing controller and retain its execution result.
	exitErrCh := make(chan error, 1)
	relCtrl, err := c.bus.AddController(ctx, ctrl, func(exitErr error) {
		exitErrCh <- exitErr
	})
	if err != nil {
		return err
	}
	defer relCtrl()

	// Confirm the routing controller is attached before waiting on its lifetime.
	if err := sendReady(); err != nil {
		return err
	}

	// Keep the routing controller attached until cancellation or execution failure.
	for {
		select {
		case <-ctx.Done():
			return context.Canceled
		case err := <-exitErrCh:
			if err == nil {
				continue
			}
			return err
		}
	}
}

// Close releases any resources used by the controller.
// Error indicates any issue encountered releasing.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var (
	_ controller.Controller               = (*Controller)(nil)
	_ bldr_web_plugin.SRPCWebPluginServer = (*Controller)(nil)
	_ srpc.Invoker                        = (*Controller)(nil)
)
