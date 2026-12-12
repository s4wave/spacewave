package plugin_entrypoint

import (
	"context"
	"io/fs"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_controller "github.com/aperturerobotics/controllerbus/controller/configset/controller"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/bldr/core"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_entrypoint_controller "github.com/s4wave/spacewave/bldr/plugin/entrypoint/controller"
	plugin_host_configset "github.com/s4wave/spacewave/bldr/plugin/host/configset"
	plugin_host_storage_volume "github.com/s4wave/spacewave/bldr/plugin/host/storage/volume"
	vardef "github.com/s4wave/spacewave/bldr/plugin/vardef"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
	"github.com/s4wave/spacewave/bldr/storage"
	storage_controller "github.com/s4wave/spacewave/bldr/storage/controller"
	web_fetch_service "github.com/s4wave/spacewave/bldr/web/fetch/service"
	web_runtime "github.com/s4wave/spacewave/bldr/web/runtime"
	node_controller "github.com/s4wave/spacewave/db/node/controller"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_rpc_client "github.com/s4wave/spacewave/db/unixfs/rpc/client"
	volume_rpc_client "github.com/s4wave/spacewave/db/volume/rpc/client"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	bifrost_rpc_access "github.com/s4wave/spacewave/net/rpc/access"
	"github.com/sirupsen/logrus"
)

// AddFactoryFunc is a callback to add a factory.
type AddFactoryFunc func(b bus.Bus) []controller.Factory

// BuildConfigSetFunc is a function to build a list of ConfigSet to apply.
type BuildConfigSetFunc func(ctx context.Context, b bus.Bus, le *logrus.Entry) ([]configset.ConfigSet, error)

// AcceptPluginHostStreamsFunc serves incoming plugin host streams and reports
// when the handler is ready.
type AcceptPluginHostStreamsFunc func(ctx context.Context, srv *srpc.Server, ready func()) error

// EntrypointOriginID identifies the plugin entrypoint as a directive origin.
// It covers directives the entrypoint and its served streams add outside a
// controller.
const EntrypointOriginID = "bldr/plugin/entrypoint"

// ExecutePluginEntrypoint builds the bus & starts common controllers.
func ExecutePluginEntrypoint(
	rctx context.Context,
	le *logrus.Entry,
	meta *bldr_plugin.PluginMeta,
	addFactoryFuncs []AddFactoryFunc,
	configSetFuncs []BuildConfigSetFunc,
	pluginHostClient srpc.Client,
	acceptPluginHostStreams AcceptPluginHostStreamsFunc,
) error {
	// Build the release chain for every started controller.
	var rels []func()
	rel := func() {
		for _, rel := range rels {
			rel()
		}
	}

	// cancel the root context when exiting
	ctx, ctxCancel := context.WithCancel(rctx)
	defer ctxCancel()

	// Record the entrypoint as the origin of directives it adds outside a
	// controller.
	ctx = directive.WithOriginController(ctx, EntrypointOriginID)

	// Look up the plugin information.
	pluginHost := bldr_plugin.NewSRPCPluginHostClient(pluginHostClient)
	pluginInfo, err := pluginHost.GetPluginInfo(ctx, &bldr_plugin.GetPluginInfoRequest{})
	if err != nil {
		return err
	}

	// Attach this plugin identity and binding to the entrypoint context.
	ctx = bldr_plugin.WithPluginContextInfo(
		ctx,
		bldr_plugin.NewPluginContextInfo(
			meta.CloneVT(),
			pluginInfo.GetInstanceKey(),
			pluginInfo.GetManifestRef().GetManifestRef().GetRootRef().GetHash().MarshalString(),
		),
	)

	// Start the core controller bus.
	b, sr, err := core.NewCoreBus(ctx, le)
	if err != nil {
		return err
	}

	// add built-in factories
	sr.AddFactory(plugin_host_configset.NewFactory(b))
	sr.AddFactory(plugin_host_storage_volume.NewFactory(b))

	// add provided factories
	for _, fn := range addFactoryFuncs {
		if fn != nil {
			for _, factory := range fn(b) {
				sr.AddFactory(factory)
			}
		}
	}

	// start the node controller.
	nodeCtrl := node_controller.NewController(nil, le, b)
	nodeCtrlRel, err := b.AddController(ctx, nodeCtrl, nil)
	if err != nil {
		rel()
		return err
	}
	rels = append(rels, nodeCtrlRel)

	// load configset controller
	csCtrl, err := configset_controller.NewController(le, b)
	if err != nil {
		return err
	}
	csRel, err := b.AddController(
		ctx,
		csCtrl,
		nil,
	)
	if err != nil {
		return err
	}
	rels = append(rels, csRel)

	// load root config sets
	var configSets []configset.ConfigSet
	for _, configSetFn := range configSetFuncs {
		confSets, err := configSetFn(ctx, b, le)
		if err != nil {
			rel()
			return err
		}
		configSets = append(configSets, confSets...)
	}

	// start the plugin entrypoint controller
	pluginEntryCtrl := plugin_entrypoint_controller.NewController(b, le, meta, pluginHost)
	pluginEntryCtrlRel, err := b.AddController(ctx, pluginEntryCtrl, nil)
	if err != nil {
		rel()
		return err
	}
	rels = append(rels, pluginEntryCtrlRel)

	// handle Fetch requests via bus Fetch
	webFetchViaBus := web_fetch_service.NewController(le, b, &web_fetch_service.Config{
		NotFoundIfIdle: true,
	})
	webFetchViaBusRel, err := b.AddController(ctx, webFetchViaBus, nil)
	if err != nil {
		rel()
		return err
	}
	rels = append(rels, webFetchViaBusRel)

	// Record the manifest ref and the host storage id.
	pluginManifestRef := pluginInfo.GetManifestRef()
	if pluginInfo.GetHostStorageId() != "" {
		ctx = storage.WithHostStorageID(ctx, "default")
	}
	le.Infof(
		"plugin information received from host w/ manifest: %s",
		pluginManifestRef.GetManifestRef().MarshalString(),
	)

	// errCh will interrupt the program
	errCh := make(chan error, 5)
	handleErr := func(err error) {
		handlePluginEntrypointError(errCh, err)
	}

	// Controller errors interrupt the entrypoint through errCh.

	// Hosts without storage omit the volume capability.
	if hostVolumeInfo := pluginInfo.GetHostVolumeInfo(); hostVolumeInfo.SizeVT() != 0 {
		hostVolumeController := volume_rpc_client.NewProxyVolumeControllerWithClient(
			b,
			le,
			hostVolumeInfo,
			[]string{bldr_plugin.PluginVolumeID},
			pluginHostClient,
			bldr_plugin.HostVolumeServiceIDPrefix,
		)
		relHostVolumeController, err := b.AddController(ctx, hostVolumeController, handleErr)
		if err != nil {
			rel()
			return err
		}
		rels = append(rels, relHostVolumeController)
	}

	// serve the plugin assets filesystem
	pluginAssetsFsCtrl := BuildPluginAssetsFSController(le, b, pluginHostClient, meta.GetPluginId())
	relPluginAssetsFsCtrl, err := b.AddController(ctx, pluginAssetsFsCtrl, handleErr)
	if err != nil {
		rel()
		return err
	}
	rels = append(rels, relPluginAssetsFsCtrl)

	// serve the plugin dist filesystem
	pluginDistFsCtrl := BuildPluginDistFSController(le, b, pluginHostClient, meta.GetPluginId())
	relPluginDistFsCtrl, err := b.AddController(ctx, pluginDistFsCtrl, handleErr)
	if err != nil {
		rel()
		return err
	}
	rels = append(rels, relPluginDistFsCtrl)

	// apply config sets
	mergedConfigSet := configset.MergeConfigSets(configSets...)
	waitConfigSetStarted, csetRel, err := applyStartupConfigSet(ctx, b, mergedConfigSet)
	if err != nil {
		rel()
		return err
	}
	rels = append(rels, csetRel)

	// Serve the plugin RPC mux and start initial capability registration.
	rpcMux := NewPluginRpcMux(le, b)
	srv := srpc.NewServer(rpcMux)
	err = startInitialCapabilityRegistration(
		ctx,
		srv,
		acceptPluginHostStreams,
		errCh,
		func(ctx context.Context) error {
			// Startup controllers are initial capabilities: callers of a ready
			// plugin must reach the directives they resolve and the
			// capabilities they publish.
			if err := waitConfigSetStarted(ctx); err != nil {
				return err
			}
			if pluginInfo.GetStandalone() {
				return nil
			}
			return completeInitialCapabilityRegistration(ctx, b)
		},
	)
	if err != nil {
		rel()
		return err
	}

	// Start the plugin storage controller and use the default storage id.
	// On js/wasm the default storage resolves to direct OPFS access, and on
	// native it proxies through the plugin host via RPC.
	storages := buildPluginStorages(b, sr, pluginInfo.GetHostStorageId())
	hostStorageCtrl := storage_controller.BuildStorageController(
		bldr_plugin.HostStorageID,
		storages,
		controller.NewInfo(
			"plugin/host/storage",
			Version,
			"plugin host storage controller",
		),
	)
	relHostStorageCtrl, err := b.AddController(ctx, hostStorageCtrl, handleErr)
	if err != nil {
		rel()
		return err
	}
	defer relHostStorageCtrl()

	// A separate goroutine is required because AcceptMuxedConn might not
	// notice ctx is canceled until after a connection arrives.
	select {
	case <-ctx.Done():
		rel()
		return context.Canceled
	case err := <-errCh:
		rel()
		return err
	}
}

// NewPluginRpcMux serves the plugin host's calls into this plugin. Unknown
// services wait on the plugin bus for a LookupRpcService resolver.
func NewPluginRpcMux(le *logrus.Entry, b bus.Bus) srpc.Mux {
	// Build the mux around the bus-backed RPC invoker.
	rpcMux := srpc.NewMux(bifrost_rpc.NewInvoker(b, bldr_plugin.HostServerIDPrefix+"default", true))

	// Go plugins support prepared activation (P1) by default. A plugin with
	// staged core registrations (such as s4wave_plugin_registration.Holder) or
	// an explicit InPlaceActivation declaration resolves SRPCActivationServiceID
	// on its bus; defaultPreparedActivation delegates to it when present.
	_ = bldr_plugin.SRPCRegisterActivation(rpcMux, &defaultPreparedActivation{b: b})

	// handle ManifestFetch requests via bus ManifestFetch.
	pluginFetchViaBus := manifest.NewManifestFetchViaBus(le, b)
	_ = manifest.SRPCRegisterManifestFetch(rpcMux, pluginFetchViaBus)

	// handle AccessRpcService requests via bus LookupRpcService.
	accessRpcServiceServer := bifrost_rpc_access.NewAccessRpcServiceServer(
		b,
		true,
		func(remoteServerID string) (string, error) {
			if remoteServerID == "" {
				remoteServerID = "default"
			}
			return bldr_plugin.HostServerIDPrefix + remoteServerID, nil
		},
	)
	_ = bifrost_rpc_access.SRPCRegisterAccessRpcService(rpcMux, accessRpcServiceServer)

	// handle incoming PluginRpc calls by forwarding to the bus
	_ = bldr_plugin.SRPCRegisterPlugin(rpcMux, bldr_plugin.NewPluginServer(b))

	// Return the assembled mux.
	return rpcMux
}

// InPlaceActivation returns an Activation server for plugins that declare
// in-place replacement (P2) instead of prepared activation (P1).
func InPlaceActivation() bldr_plugin.SRPCActivationServer {
	return inPlaceActivation{}
}

// inPlaceActivation reports that a plugin declares in-place replacement.
type inPlaceActivation struct{}

// Check reports the in-place replacement contract.
func (inPlaceActivation) Check(context.Context, *bldr_plugin.CheckActivationRequest) (*bldr_plugin.CheckActivationResponse, error) {
	return nil, srpc.ErrUnimplemented
}

// Activate is never called for a plugin that reports in-place replacement.
func (inPlaceActivation) Activate(context.Context, *bldr_plugin.ActivatePluginRequest) (*bldr_plugin.ActivatePluginResponse, error) {
	return nil, srpc.ErrUnimplemented
}

// defaultPreparedActivation serves prepared activation (P1) by default and
// delegates to a bus-registered Activation service when the plugin provides one.
type defaultPreparedActivation struct {
	b bus.Bus
}

// lookupBusActivation returns an Activation client registered on the plugin bus
// without blocking when none is registered.
func (a *defaultPreparedActivation) lookupBusActivation(ctx context.Context) (bldr_plugin.SRPCActivationClient, func(), error) {
	// Perform a non-blocking lookup for a plugin-provided Activation service.
	svcs, _, ref, err := bifrost_rpc.ExLookupRpcService(
		ctx,
		a.b,
		bldr_plugin.SRPCActivationServiceID,
		bldr_plugin.HostServerIDPrefix+"default",
		false,
		nil,
	)
	if err != nil {
		return nil, nil, err
	}
	if len(svcs) == 0 {
		if ref != nil {
			ref.Release()
		}
		return nil, nil, nil
	}

	// Wrap the resolved invoker in an in-memory SRPC client.
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(svcs[0])))
	return bldr_plugin.NewSRPCActivationClient(client), ref.Release, nil
}

// Check delegates to a bus-registered Activation service or accepts prepared swap.
func (a *defaultPreparedActivation) Check(ctx context.Context, req *bldr_plugin.CheckActivationRequest) (*bldr_plugin.CheckActivationResponse, error) {
	// Delegate when the plugin registered a custom activation contract.
	client, release, err := a.lookupBusActivation(ctx)
	if err != nil {
		return nil, err
	}
	if client != nil {
		defer release()
		return client.Check(ctx, req)
	}

	// Accept prepared activation (P1) by default.
	return &bldr_plugin.CheckActivationResponse{}, nil
}

// Activate delegates to a bus-registered Activation service or completes immediately.
func (a *defaultPreparedActivation) Activate(ctx context.Context, req *bldr_plugin.ActivatePluginRequest) (*bldr_plugin.ActivatePluginResponse, error) {
	// Delegate when the plugin registered staged registrations to flip.
	client, release, err := a.lookupBusActivation(ctx)
	if err != nil {
		return nil, err
	}
	if client != nil {
		defer release()
		return client.Activate(ctx, req)
	}

	// No staged registrations to flip; scheduler admitExecution switches RPC alias.
	return &bldr_plugin.ActivatePluginResponse{}, nil
}

// startInitialCapabilityRegistration serves incoming plugin host streams and
// waits for the handler to become ready before completing initial capability
// registration.
func startInitialCapabilityRegistration(
	ctx context.Context,
	srv *srpc.Server,
	acceptPluginHostStreams AcceptPluginHostStreamsFunc,
	errCh chan error,
	complete func(context.Context) error,
) error {
	// The stream handler is required to serve the plugin host.
	if acceptPluginHostStreams == nil {
		return errors.New("plugin host stream handler is not configured")
	}

	// Serve streams until the handler reports readiness.
	readyCh := make(chan struct{})
	var readyOnce sync.Once
	go func() {
		if err := acceptPluginHostStreams(ctx, srv, func() {
			readyOnce.Do(func() {
				close(readyCh)
			})
		}); err != nil {
			errCh <- err
		}
	}()

	// Wait for readiness, an error, or the context ending.
	select {
	case <-readyCh:
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}

	// Complete the initial capability registration.
	return complete(ctx)
}

// applyStartupConfigSet applies the plugin's startup controllers. The returned
// wait func returns once every controller in set is running or reported an
// error, and the first pass of each running InitialCapabilityRegistrar has
// settled. It fails with the host's refusal when the plugin's hostConfigSet
// was refused, since that refusal is final and the plugin cannot start as
// built.
func applyStartupConfigSet(ctx context.Context, b bus.Bus, set configset.ConfigSet) (func(context.Context) error, func(), error) {
	// Wait for the set to settle, then for each registrar it started.
	started := make(chan struct{})
	var registrars []bldr_plugin.InitialCapabilityRegistrar
	var refused error
	wait := func(ctx context.Context) error {
		select {
		case <-started:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		if refused != nil {
			return refused
		}
		for _, registrar := range registrars {
			if err := registrar.WaitInitialCapabilities(ctx); err != nil {
				return err
			}
		}
		return nil
	}

	// An empty set reports started immediately.
	if len(set) == 0 {
		close(started)
		return wait, func() {}, nil
	}

	// Track the settled state of each controller key by directive value.
	// The started channel closes once every key has settled, after the
	// registrars among them are recorded.
	var mtx sync.Mutex
	var closed bool
	settled := make(map[uint32]configset.State)
	update := func() {
		// Wait until every controller key has settled.
		keys := make(map[string]configset.State, len(settled))
		for _, st := range settled {
			keys[st.GetId()] = st
		}
		if closed || len(keys) < len(set) {
			return
		}

		// Record the registrars and any refusal, then report the set started.
		closed = true
		for _, st := range keys {
			if err := st.GetError(); errors.Is(err, bldr_plugin.ErrNotHostPlugin) {
				refused = err
			}
			if registrar, ok := st.GetController().(bldr_plugin.InitialCapabilityRegistrar); ok {
				registrars = append(registrars, registrar)
			}
		}
		close(started)
	}
	_, ref, err := b.AddDirective(
		ctx,
		configset.NewApplyConfigSet(set),
		directive.NewCallbackHandler(
			func(v directive.AttachedValue) {
				// Ignore attached values that are not settled states.
				st, ok := v.GetValue().(configset.State)
				if !ok || (st.GetController() == nil && st.GetError() == nil) {
					return
				}

				// Record the settled controller key and check completion.
				mtx.Lock()
				settled[v.GetValueID()] = st
				update()
				mtx.Unlock()
			},
			func(v directive.AttachedValue) {
				// Drop the value's settled key when it detaches.
				mtx.Lock()
				delete(settled, v.GetValueID())
				mtx.Unlock()
			},
			nil,
		),
	)
	if err != nil {
		return nil, nil, err
	}

	// Release the directive reference to stop tracking the config set.
	return wait, ref.Release, nil
}

// completeInitialCapabilityRegistration tells the plugin host that the plugin
// finished registering its initial capabilities and can serve requests.
func completeInitialCapabilityRegistration(ctx context.Context, b bus.Bus) error {
	// Reach the plugin host root resource through the host service prefix.
	resourceService := resource.NewSRPCResourceServiceClientWithServiceID(
		bifrost_rpc.NewBusClient(b),
		bldr_plugin.HostServiceIDPrefix+resource.SRPCResourceServiceServiceID,
	)
	client, err := resource_client.NewClient(ctx, resourceService)
	if err != nil {
		return errors.Wrap(err, "connect to plugin host resource")
	}
	defer client.Release()

	// Access the plugin host root resource client.
	rootRef := client.AccessRootResource()
	defer rootRef.Release()
	rootClient, err := rootRef.GetClient()
	if err != nil {
		return errors.Wrap(err, "access plugin host root resource")
	}

	// The host root outlives this client, so the signal stays recorded
	// after the client is released.
	service := sdk_plugin_host.NewSRPCPluginHostResourceServiceClient(rootClient)
	_, err = service.CompleteInitialCapabilityRegistration(
		ctx,
		&sdk_plugin_host.CompleteInitialCapabilityRegistrationRequest{},
	)
	return errors.Wrap(err, "complete initial capability registration")
}

// handlePluginEntrypointError forwards an entrypoint error to errCh,
// dropping normal client-close errors.
func handlePluginEntrypointError(errCh chan<- error, err error) {
	// Normal web runtime client closes are dropped.
	if web_runtime.IsNormalWebRuntimeClientClose(err) {
		return
	}

	// Forward the error without blocking when the channel is full.
	select {
	case errCh <- err:
	default:
	}
}

// isExpectedPluginEntrypointError reports whether the error is an
// expected entrypoint shutdown error.
func isExpectedPluginEntrypointError(err error) bool {
	return err == context.Canceled || web_runtime.IsNormalWebRuntimeClientClose(err)
}

// BuildPluginAssetsFSController builds a unixfs_access controller for the plugin assets.
func BuildPluginAssetsFSController(le *logrus.Entry, b bus.Bus, pluginHostClient srpc.Client, pluginID string) *unixfs_access.Controller {
	fsCursorSvcClient := unixfs_rpc.NewSRPCFSCursorServiceClientWithServiceID(pluginHostClient, bldr_plugin.PluginAssetsServiceID)
	return unixfs_access.NewController(
		le,
		b,
		controller.NewInfo(
			"plugin/entrypoint/client/fs/assets",
			Version,
			"plugin assets filesystem",
		),
		[]string{bldr_plugin.PluginAssetsFsId(""), bldr_plugin.PluginAssetsFsId(pluginID)},
		unixfs_rpc_client.NewFSHandleBuilder(fsCursorSvcClient),
	)
}

// BuildPluginDistFSController builds a unixfs_access controller for the plugin dist fs.
func BuildPluginDistFSController(le *logrus.Entry, b bus.Bus, pluginHostClient srpc.Client, pluginID string) *unixfs_access.Controller {
	fsCursorSvcClient := unixfs_rpc.NewSRPCFSCursorServiceClientWithServiceID(pluginHostClient, bldr_plugin.PluginDistServiceID)
	return unixfs_access.NewController(
		le,
		b,
		controller.NewInfo(
			"plugin/entrypoint/client/fs/dist",
			Version,
			"plugin dist filesystem",
		),
		[]string{bldr_plugin.PluginDistFsId(""), bldr_plugin.PluginDistFsId(pluginID)},
		unixfs_rpc_client.NewFSHandleBuilder(fsCursorSvcClient),
	)
}

// ConfigSetFuncFromFS builds a ConfigSetFunc which parses a file in a FS as a ConfigSet.
func ConfigSetFuncFromFS(ifs fs.FS, fileName string) BuildConfigSetFunc {
	return func(ctx context.Context, b bus.Bus, le *logrus.Entry) ([]configset.ConfigSet, error) {
		// Read and unmarshal the config set file.
		data, err := fs.ReadFile(ifs, fileName)
		if err != nil {
			return nil, err
		}
		set := &configset_proto.ConfigSet{}
		if err := set.UnmarshalVT(data); err != nil {
			return nil, err
		}

		// Resolve the config set against the bus.
		cset, err := set.Resolve(ctx, b)
		if err != nil {
			return nil, err
		}
		return []configset.ConfigSet{cset}, nil
	}
}

// PluginDevInfoFromFile loads a PluginDevInfo object from a .bin file.
func PluginDevInfoFromFile(filePath string) (*vardef.PluginDevInfo, error) {
	// Read and unmarshal the dev info file.
	dat, err := readFile(filePath)
	if err != nil {
		return nil, err
	}
	info := &vardef.PluginDevInfo{}
	if err := info.UnmarshalVT(dat); err != nil {
		return nil, err
	}
	return info, nil
}

// UnmarshalPluginMeta unmarshals the plugin meta information.
func UnmarshalPluginMeta(pluginMetaB58 string) (*bldr_plugin.PluginMeta, error) {
	return bldr_plugin.UnmarshalPluginMetaB58(pluginMetaB58)
}

// UnmarshalPluginStartInfo unmarshals the plugin start information.
func UnmarshalPluginStartInfo(pluginStartInfoJsonB64 string) (*bldr_plugin.PluginStartInfo, error) {
	return bldr_plugin.UnmarshalPluginStartInfoJsonBase64(pluginStartInfoJsonB64)
}
