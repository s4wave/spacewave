package plugin_space

import (
	"context"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	plugin_list "github.com/s4wave/spacewave/core/plugin/list"
	process_binding "github.com/s4wave/spacewave/core/plugin/process"
	"github.com/s4wave/spacewave/core/plugin/space/loadedplugins"
	"github.com/s4wave/spacewave/core/plugin/space/pluginids"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_objecttypes "github.com/s4wave/spacewave/core/space/world/objecttypes"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_process "github.com/s4wave/spacewave/sdk/process"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	objecttype_controller "github.com/s4wave/spacewave/sdk/world/objecttype/controller"
	"github.com/sirupsen/logrus"
)

// ControllerID is the controller ID.
const ControllerID = "plugin/space"

// Version is the version of this controller.
var Version = controller.MustParseVersion("0.0.1")

// controllerDescrip is the controller description.
var controllerDescrip = "loads Space plugins and resolves FetchManifest for a Space"

// processConfig is the process an approved binding runs for one object key.
type processConfig struct {
	// typeID is the ObjectType whose factory runs the process.
	typeID string
	// ws is the Space World the process reads.
	ws world.WorldState
}

// pluginReference holds one LoadPlugin directive the Space keeps loaded.
type pluginReference struct {
	// ref is the LoadPlugin directive reference.
	ref directive.Reference
	// releaseState stops watching the plugin state.
	releaseState func()
	// manifestKeys are the sorted artifact keys of the admitted manifests
	// the load specifies, empty for a load that specifies none.
	manifestKeys []string
	// manifests are the World manifests the load specifies.
	manifests []*manifest.ManifestRef
	// replaced are the World manifests the load it replaced specifies,
	// until a lost admission releases that load.
	replaced []*manifest.ManifestRef
	// releasePrevious releases the load this one replaced, once.
	releasePrevious func()
}

// release releases the load and any load it replaced.
func (r pluginReference) release() {
	r.releaseState()
	r.ref.Release()
	r.releasePrevious()
}

// processRetryBackoff paces restarts of a failed process.
var processRetryBackoff = &backoff.Backoff{
	BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
	Exponential: &backoff.Exponential{
		InitialInterval: 1000,
		MaxInterval:     30000,
		Multiplier:      2,
	},
}

// Controller loads plugins for a Space and resolves FetchManifest directives by
// watching the Space world.
//
// Watches SpaceSettings in the Space world reactively. When plugin_ids or the
// plugin demand change, reconciles LoadPlugin directives: adds directives for
// newly listed and demanded plugins and releases the others.
//
// For FetchManifest: resolves FetchManifest directives for manifest IDs
// matching the current SpaceSettings and account plugin IDs. Uses a shared world watch
// loop with broadcast to handle resolver set changes. With a manifest source,
// listed requests also resolve from the parent bus.
//
// Also reconciles process bindings: starts enabled persistent processes, stops
// processes that are removed or disabled, and deletes the bindings of deleted
// World objects.
type Controller struct {
	*bus.BusController[*Config]

	// bcast guards resolvers, pluginIDs, bindingsStale, boundKeys, and
	// processConfigs.
	bcast broadcast.Broadcast
	// resolverBcast fires when the resolver set changes.
	resolverBcast broadcast.Broadcast
	// manifestSource resolves listed manifests from the parent bus.
	manifestSource bus.Bus
	// policyStore optionally injects the Device PolicyStore (used in tests);
	// when nil, catalog resolution looks up PolicyStore on manifestSource.
	policyStore *device_policy.PolicyStore
	// loadTarget receives listed LoadPlugin directives when Space runs in a plugin.
	loadTarget bus.Bus
	// demanded reports whether a listed plugin should stay loaded.
	demanded func(pluginID string) bool
	// accountPlugins returns the account plugin list, or is nil without one.
	accountPlugins func() []string
	// replayPlugins returns the plugins a waiting replay demands, which load
	// even when the Space no longer lists them, or is nil.
	replayPlugins func() []string
	// bindingsChanged is called after the controller deletes a process binding.
	bindingsChanged func()
	// resolvers is the set of active FetchManifest resolvers.
	resolvers map[*resolverEntry]struct{}
	// sourceRoots holds the manifest roots the parent source supplied, by
	// plugin. Only added to. Protected by bcast.
	sourceRoots map[sourceRoot]struct{}
	// pluginIDs is the current set of plugin IDs from SpaceSettings and the account.
	// Updated each world watch cycle. Protected by bcast.
	pluginIDs []string
	// loadedPlugins tracks demanded plugin startup readiness.
	loadedPlugins loadedplugins.State
	// unadmittedBcast guards unadmitted.
	unadmittedBcast broadcast.Broadcast
	// unadmitted lists the plugins that wait for this device to approve a
	// build, by plugin ID. Each update replaces the map instead of changing it.
	unadmitted map[string]*UnadmittedInstall
	// bindingsStale reports that the process bindings may have changed since
	// the last reconcile read them. Protected by bcast.
	bindingsStale bool
	// boundKeys is the object keys of the process bindings the last reconcile
	// kept. Protected by bcast.
	boundKeys []string
	// processConfigs tracks the current enabled process configuration by object key.
	processConfigs map[string]processConfig
	// processes tracks active process routines by object key.
	processes *keyed.Keyed[string, processConfig]
	// watchLoop is the active world watch loop while Execute is running.
	watchLoop *world_control.WatchLoop
}

// NotifyChanged wakes the watch loop to reconcile external state changes, and
// rereads the process bindings.
func (c *Controller) NotifyChanged() {
	var watchLoop *world_control.WatchLoop
	c.markBindingsStale()
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		watchLoop = c.watchLoop
	})
	if watchLoop != nil {
		watchLoop.Wake()
	}
}

// GetLoadedPluginIDsAndWaitCh returns loaded plugin IDs and a channel closed when they change.
func (c *Controller) GetLoadedPluginIDsAndWaitCh() ([]string, <-chan struct{}) {
	return c.loadedPlugins.GetAndWaitCh()
}

// GetRequestedPluginIDsAndWaitCh returns the sorted manifest IDs with a live
// FetchManifest in the Space, and a channel closed when the resolver set
// changes. A requested plugin that SpaceSettings does not list waits until it
// is listed.
func (c *Controller) GetRequestedPluginIDsAndWaitCh() ([]string, <-chan struct{}) {
	// Collect the requested manifest IDs and the change channel under the lock.
	var ids []string
	var waitCh <-chan struct{}
	c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		for entry := range c.resolvers {
			ids = append(ids, entry.dir.GetManifestId())
		}
		waitCh = getWaitCh()
	})

	// Return the sorted IDs without repeats.
	slices.Sort(ids)
	return slices.Compact(ids), waitCh
}

// FactoryOption configures a Space plugin controller factory.
type FactoryOption func(*factoryConfig)

// factoryConfig holds the options applied by FactoryOption.
type factoryConfig struct {
	manifestSource  bus.Bus
	loadTarget      bus.Bus
	policyStore     *device_policy.PolicyStore
	demanded        func(pluginID string) bool
	accountPlugins  func() []string
	replayPlugins   func() []string
	bindingsChanged func()
}

// WithManifestSource permits listed Space plugins to fetch manifests from
// source in addition to the Space World.
func WithManifestSource(source bus.Bus) FactoryOption {
	return func(conf *factoryConfig) { conf.manifestSource = source }
}

// WithLoadTarget sends listed Space plugin load directives to target.
func WithLoadTarget(target bus.Bus) FactoryOption {
	return func(conf *factoryConfig) { conf.loadTarget = target }
}

// WithPluginDemand keeps loaded only the listed plugins for which demanded
// returns true. Without it, every listed plugin stays loaded. Call
// NotifyChanged after the demand changes.
func WithPluginDemand(demanded func(pluginID string) bool) FactoryOption {
	return func(conf *factoryConfig) { conf.demanded = demanded }
}

// WithAccountPlugins loads the plugins accountPlugins returns alongside the
// plugins the Space lists. Call NotifyChanged after the list changes.
func WithAccountPlugins(accountPlugins func() []string) FactoryOption {
	return func(conf *factoryConfig) { conf.accountPlugins = accountPlugins }
}

// WithReplayPlugins loads the plugins that replayPlugins returns even when the
// Space no longer lists them. A replay needs them when it reaches an operation
// that they handle. As with a listed plugin, a build runs only if it belongs to
// the signed release or the development build, or if the user of this device
// approved it. Call NotifyChanged after the list changes.
func WithReplayPlugins(replayPlugins func() []string) FactoryOption {
	return func(conf *factoryConfig) { conf.replayPlugins = replayPlugins }
}

// WithProcessBindingsChanged calls notify after the controller deletes the
// process binding of a deleted World object, so binding views can refresh.
func WithProcessBindingsChanged(notify func()) FactoryOption {
	return func(conf *factoryConfig) { conf.bindingsChanged = notify }
}

// WithPolicyStore injects a Device PolicyStore directly for catalog Space
// approval checks in tests. Production callers look up PolicyStore on
// manifestSource automatically.
func WithPolicyStore(store *device_policy.PolicyStore) FactoryOption {
	return func(conf *factoryConfig) { conf.policyStore = store }
}

// NewFactory constructs the component factory.
func NewFactory(b bus.Bus, opts ...FactoryOption) controller.Factory {
	factoryConf := factoryConfig{}
	for _, opt := range opts {
		opt(&factoryConf)
	}
	return bus.NewBusControllerFactory(
		b,
		ConfigID,
		ControllerID,
		Version,
		controllerDescrip,
		func() *Config {
			return &Config{}
		},
		func(base *bus.BusController[*Config]) (*Controller, error) {
			return newController(base, factoryConf), nil
		},
	)
}

// newController constructs the Space controller and its process routines.
func newController(base *bus.BusController[*Config], factoryConf factoryConfig) *Controller {
	// Build the plugin and process reconciliation state.
	c := &Controller{
		BusController:   base,
		manifestSource:  factoryConf.manifestSource,
		policyStore:     factoryConf.policyStore,
		loadTarget:      factoryConf.loadTarget,
		demanded:        factoryConf.demanded,
		accountPlugins:  factoryConf.accountPlugins,
		replayPlugins:   factoryConf.replayPlugins,
		bindingsChanged: factoryConf.bindingsChanged,
		resolvers:       make(map[*resolverEntry]struct{}),
		bindingsStale:   true,
		processConfigs:  make(map[string]processConfig),
	}

	// Bind process routines to this controller before it can execute.
	c.initProcesses()
	return c
}

// initProcesses binds the process routines to their owning controller.
// It runs once during construction, before Execute or any published reference.
func (c *Controller) initProcesses() {
	c.processes = keyed.NewKeyedWithLogger(
		c.buildProcessRoutine,
		c.GetLogger().WithField("subsystem", "process"),
		keyed.WithRetry[string, processConfig](processRetryBackoff),
	)
}

// Execute executes the controller goroutine.
func (c *Controller) Execute(ctx context.Context) error {
	// Skip a controller with no World engine configured.
	conf := c.GetConfig()
	engineID := conf.GetEngineId()
	if engineID == "" {
		return nil
	}

	// Serve the Space's object type lookups.
	objectTypeCtrl := objecttype_controller.NewController(space_world_objecttypes.LookupObjectType)
	objectTypeRef, err := c.GetBus().AddController(ctx, objectTypeCtrl, nil)
	if err != nil {
		return err
	}
	defer objectTypeRef()

	// Forward the World bucket to the host plugin when configured.
	if conf.GetWorldBucketId() != "" {
		if conf.GetHostPluginId() == "" {
			return errors.New("host_plugin_id is required when world_bucket_id is set")
		}
		// The host connection and mounted bucket belong to the same bus that
		// receives plugin loads. Keep their RPC service on that bus as well.
		forwardBus := c.pluginBus()
		engine := world.NewBusEngine(ctx, c.GetBus(), engineID)
		defer engine.ClearContext()
		forwarder := NewCloudBlockStoreForwarder(
			c.GetLogger().WithField("subsystem", "cloud-block-store-forwarding"),
			forwardBus,
			conf.GetSpaceId(),
			conf.GetWorldBucketId(),
			conf.GetHostPluginId(),
			engine.AccessWorldState,
		)
		forwarderRef, err := forwardBus.AddController(ctx, forwarder, nil)
		if err != nil {
			return errors.Wrap(err, "start cloud block store forwarder")
		}
		defer forwarderRef()
	}
	return c.runWorldWatchLoop(ctx, engineID)
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	switch dir := di.GetDirective().(type) {
	case manifest.FetchManifest:
		return c.resolveFetchManifest(ctx, di, dir)
	case bldr_plugin.AdmitPluginRoot:
		return c.resolveAdmitPluginRoot(dir)
	case plugin_list.ListAvailablePlugins:
		return c.resolveListAvailablePlugins(ctx, di, dir)
	case objecttype.LookupObjectType:
		return c.resolveCapabilityLookup(dir.LookupObjectTypeEngineID())
	case world.LookupWorldOp:
		return c.resolveCapabilityLookup(dir.LookupWorldOpEngineID())
	}
	return nil, nil
}

// resolveListAvailablePlugins handles a ListAvailablePlugins directive.
func (c *Controller) resolveListAvailablePlugins(
	_ context.Context,
	_ directive.Instance,
	dir plugin_list.ListAvailablePlugins,
) ([]directive.Resolver, error) {
	// Ignore requests for another Space.
	conf := c.GetConfig()
	if dir.ListAvailablePluginsSpaceID() != conf.GetSpaceId() {
		return nil, nil
	}

	// Use the current SpaceSettings plugin_ids.
	var ids []string
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		ids = slices.Clone(c.pluginIDs)
	})

	// Resolve the plugin list from the current IDs.
	return directive.R(
		plugin_list.NewResolver(c.GetBus(), dir, ids, conf.GetVolumeId(), conf.GetObjectStoreId()),
		nil,
	)
}

// resolveCapabilityLookup holds an ObjectType or operation lookup for this
// Space's engine non-idle while a desired plugin is still registering, so the
// lookup sees the plugin's capabilities instead of finding none.
func (c *Controller) resolveCapabilityLookup(engineID string) ([]directive.Resolver, error) {
	if engineID == "" || engineID != c.GetConfig().GetEngineId() {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
		for {
			pending, waitCh := c.GetRegistrationPendingAndWaitCh()
			handler.MarkIdle(!pending)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-waitCh:
			}
		}
	}), nil)
}

// GetRegistrationPendingAndWaitCh reports whether a desired plugin is still
// registering its capabilities, and returns a channel closed when that changes.
func (c *Controller) GetRegistrationPendingAndWaitCh() (bool, <-chan struct{}) {
	return c.loadedPlugins.HasPendingAndWaitCh()
}

// resolveFetchManifest handles a FetchManifest directive. The Space World
// resolver always runs. processResolvers resolves the directive from World
// state. With a manifest source, a second resolver relays listed requests to
// the parent bus, so a manifest resolves whether it is stored in the Space
// World or supplied by the parent.
func (c *Controller) resolveFetchManifest(
	_ context.Context,
	_ directive.Instance,
	dir manifest.FetchManifest,
) ([]directive.Resolver, error) {
	if dir.GetManifestId() == "" {
		return nil, nil
	}

	resolvers := []directive.Resolver{directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
		return c.resolveWorldFetchManifest(ctx, handler, dir)
	})}
	if c.manifestSource != nil {
		resolvers = append(resolvers, directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
			return c.resolveSourceFetchManifest(ctx, handler, dir)
		}))
	}
	return resolvers, nil
}

// resolveWorldFetchManifest registers a resolver entry for processResolvers
// until ctx ends.
func (c *Controller) resolveWorldFetchManifest(
	ctx context.Context,
	handler directive.ResolverHandler,
	dir manifest.FetchManifest,
) error {
	// Register the resolver entry and wake the resolver watchers.
	entry := &resolverEntry{ctx: ctx, dir: dir, handler: handler}
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.resolvers[entry] = struct{}{}
		broadcast()
	})
	c.resolverBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})

	// Deregister the entry when the directive context ends.
	defer func() {
		c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			delete(c.resolvers, entry)
			broadcast()
		})
		c.resolverBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			broadcast()
		})
	}()

	// Wait for the directive context to end.
	<-ctx.Done()
	return ctx.Err()
}

// runWorldWatchLoop runs the world watch loop that reconciles LoadPlugin
// directives from SpaceSettings and processes FetchManifest resolvers.
// Always runs while the controller is alive (not gated on resolver presence).
func (c *Controller) runWorldWatchLoop(ctx context.Context, engineID string) error {
	// Reconcile plugins, resolvers, and processes on every World state change.
	// Build the loop before the catalog resolver and the admission gate, because
	// both call Wake from other goroutines and the resolver can do so at once.
	// The loop remembers a Wake call made before its first wait.
	le := c.GetLogger()
	loads := &pluginLoads{
		refs:               make(map[string]pluginReference),
		pinned:             make(map[string]pinnedManifests),
		autoApproveChecked: make(map[sourceRoot]struct{}),
	}
	watchLoop := world_control.NewWatchLoop(le, "", world_control.NewWaitForStateHandler(func(
		ctx context.Context,
		ws world.WorldState,
		_ world.ObjectState,
		_ *block.Cursor,
		_ uint64,
	) (bool, error) {
		c.reconcilePlugins(ctx, ws, loads)
		c.processResolvers(ctx, ws, loads)
		c.reconcileProcesses(ctx, ws)
		return true, nil
	}))

	// Watch the catalog policy and plugin admissions, which the handler reads
	// once the loop executes below.
	loads.catalog = newCatalogManifestResolver(ctx, c.policyBus(), le, c.policyStore, watchLoop.Wake)
	loads.gate = newAdmissionGate(c.GetBus(), c.GetConfig().GetSessionPeerId(), watchLoop.Wake)

	// Release the process set and plugin references when the loop ends.
	defer func() {
		// Tear down processes, plugin loads, catalog watchers, and admission gate.
		c.processes.ClearContext()
		for _, ref := range loads.refs {
			ref.release()
		}
		loads.catalog.release()
		loads.gate.release()
		c.loadedPlugins.Reset()
	}()
	c.processes.SetContext(ctx, true)

	// Publish the watch loop and clear it on return.
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.watchLoop = watchLoop
		broadcast()
	})
	defer c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if c.watchLoop == watchLoop {
			c.watchLoop = nil
			broadcast()
		}
	})

	// Wake the watch loop when the resolver set changes, and join the
	// watcher goroutine when ExecuteBusWatchLoop returns.
	loopCtx, cancelLoop := context.WithCancel(ctx)
	resolverWatchDone := make(chan struct{})
	defer func() {
		cancelLoop()
		<-resolverWatchDone
	}()
	go func() {
		defer close(resolverWatchDone)
		// Wait for each resolver-set change and wake the loop.
		for {
			var ch <-chan struct{}
			c.resolverBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
				ch = getWaitCh()
			})
			select {
			case <-loopCtx.Done():
				return
			case <-ch:
				le.Debug("resolver set changed, waking watch loop")
				watchLoop.Wake()
			}
		}
	}()

	return world_control.ExecuteBusWatchLoop(loopCtx, c.GetBus(), engineID, false, watchLoop)
}

// reconcilePlugins reads SpaceSettings from the world and reconciles LoadPlugin
// directives for the demanded plugin_ids of the Space and the account. A plugin
// on both lists keeps the Space's installation pin. A Space hosted in a plugin
// loads an unpinned plugin from the manifests hosted selects. A load specifies
// only World manifests the gate has admitted or not yet answered for, and a
// plugin only replay asks for loads like a listed one.
func (c *Controller) reconcilePlugins(ctx context.Context, ws world.WorldState, loads *pluginLoads) {
	// Read SpaceSettings from the World state.
	le := c.GetLogger()
	conf := c.GetConfig()
	settings, err := space_world.LookupSpaceSettingsBody(ctx, ws)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, le, err, "failed to lookup SpaceSettings")
		return
	}

	// Filter the plugin IDs the Space lists, then the account's, then the
	// ones a waiting replay demands.
	ids := pluginids.FilterValid(le, settings.GetPluginIds())
	if c.accountPlugins != nil {
		ids = append(ids, pluginids.Missing(ids, pluginids.FilterValid(le, c.accountPlugins()))...)
	}
	if c.replayPlugins != nil {
		ids = append(ids, pluginids.Missing(ids, pluginids.FilterValid(le, c.replayPlugins()))...)
	}

	// Update the stored pluginIDs for FetchManifest filtering.
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if !slices.Equal(c.pluginIDs, ids) {
			c.pluginIDs = ids
			broadcast()
		}
	})

	// Keep loaded only the demanded plugins.
	if c.demanded != nil {
		ids = slices.DeleteFunc(slices.Clone(ids), func(pid string) bool {
			return !c.demanded(pid)
		})
	}
	desired := make(map[string]struct{}, len(ids))
	for _, pid := range ids {
		desired[pid] = struct{}{}
	}

	// Reconcile the loaded plugin state tracker with the desired IDs.
	c.loadedPlugins.Reconcile(ids)

	// Release directives for plugins no longer listed or demanded.
	refs := loads.refs
	for pid, ref := range refs {
		if _, ok := desired[pid]; !ok {
			ref.release()
			delete(refs, pid)
		}
	}
	for pid := range loads.pinned {
		if _, ok := desired[pid]; !ok {
			delete(loads.pinned, pid)
		}
	}

	// Select the World's manifests for unpinned plugins of a hosted Space.
	installs := settings.GetPluginInstallations()
	if c.loadTarget != nil && slices.ContainsFunc(ids, func(pid string) bool {
		inst := installs[pid]
		return len(inst.GetManifestKeys()) == 0 && len(inst.GetCatalogRefs()) == 0
	}) {
		loads.hosted.refresh(ctx, c, ws)
	}
	activeFollowCatalogs := make(map[string]struct{})
	defer loads.catalog.pruneWatchers(activeFollowCatalogs)

	// Publish the plugins that wait for approval when this pass ends. An
	// approval belongs to a peer, so publish an empty list if the Space has no
	// peer.
	refused := make(map[string]UnadmittedInstall)
	defer func() {
		if loads.gate.peerID == "" {
			clear(refused)
		}
		c.setUnadmitted(loads.gate.peerID, refused)
	}()

	// Add each new load before releasing the one it replaces, so the scheduler
	// keeps the running build until the new one is ready.
	for _, pid := range ids {
		// Collect the plugin's builds, the preferred one first. A pinned plugin
		// uses its catalog references, then its installation keys. An unpinned
		// plugin of a hosted Space uses the builds selected from the World.
		inst := installs[pid]
		catalogRefs := inst.GetCatalogRefs()
		installKeys := inst.GetManifestKeys()
		var candidates []*manifest.ManifestRef
		switch {
		case len(catalogRefs) != 0 || len(installKeys) != 0:
			if len(catalogRefs) != 0 {
				candidates = append(candidates, loads.catalog.resolveRefs(ctx, pid, catalogRefs, activeFollowCatalogs)...)
			}
			if len(installKeys) != 0 {
				candidates = append(candidates, loads.lookupPinned(ctx, c, ws, pid, installKeys)...)
			}
			if len(candidates) == 0 {
				continue
			}
		case c.loadTarget != nil:
			candidates = loads.hosted.byPlugin[pid]
		}
		c.autoApproveRoots(ctx, loads, pid, candidates)
		admitted, open := loads.gate.admitted(ctx, pid, candidates)
		if refusedRefs, openPlatforms := preferredRefused(candidates, open); len(refusedRefs) != 0 {
			refused[pid] = UnadmittedInstall{Manifests: refusedRefs, OpenPlatforms: openPlatforms, hasAdmitted: len(admitted) != 0}
		}

		// Stop a build as soon as its approval is withdrawn, without waiting
		// for a replacement to run. Its load is released, so ignore what its
		// watch last reported and use the watch of the next load.
		previous, existed := refs[pid]
		if existed && loads.gate.refused(ctx, pid, previous.replaced) {
			previous.releasePrevious()
			previous.replaced = nil
			refs[pid] = previous
		}
		if existed && loads.gate.refused(ctx, pid, previous.manifests) {
			previous.release()
			delete(refs, pid)
			existed = false
			c.loadedPlugins.SetPluginState(pid, false, false)
		}

		// Some answers are still pending. Keep the current load if there is
		// one. Otherwise load every build that has not been refused. The
		// scheduler reports which build needs whose approval, and starts none
		// of them until it has every answer, so it never starts an older build
		// only to replace it. Each answer wakes the loop, and the next pass
		// updates this load.
		if len(open) != len(admitted) {
			if existed {
				continue
			}
			admitted = open
		}

		// Keep the approved build running while every newer build waits for
		// approval.
		if len(admitted) == 0 && len(candidates) != 0 && existed && len(previous.manifests) != 0 {
			continue
		}

		// Unload a pinned plugin that has no approved build. Its refused
		// preferred builds were recorded above, because the scheduler reports
		// only the builds it was asked to load.
		if len(installKeys) != 0 && len(admitted) == 0 {
			if existed {
				previous.release()
				delete(refs, pid)
			}
			c.loadedPlugins.SetPluginState(pid, false, true)
			continue
		}

		// Keep a load whose admitted manifests did not change.
		keys := artifactKeys(admitted)
		if existed && slices.Equal(previous.manifestKeys, keys) {
			continue
		}
		// The load may include pending builds, so pass the peer to make the
		// scheduler check each build. A pending build always comes with a peer,
		// because the gate refuses every build when it has none.
		demand := bldr_plugin.NewLoadPluginInstanced(pid, conf.GetSpaceId())
		if len(admitted) != 0 {
			demand = bldr_plugin.NewLoadPluginWithManifests(pid, conf.GetSpaceId(), loads.gate.peerID, admitted...)
		}

		// Add the LoadPlugin directive to the plugin bus.
		di, ref, err := c.pluginBus().AddDirective(
			ctx,
			demand,
			nil,
		)
		if err != nil {
			warnOnErrorUnlessCanceled(ctx, le, err, "failed to add LoadPlugin directive")
			c.loadedPlugins.SetPluginState(pid, false, true)
			continue
		}

		// Track the previous reference for release once the replacement runs.
		pluginID := pid
		var replaced []*manifest.ManifestRef
		if existed {
			replaced = previous.manifests
		}
		releasePrevious := sync.OnceFunc(func() {
			if existed {
				previous.release()
			}
		})
		if existed {
			previous.releaseState()
		}
		releaseState := di.AddStateCallback(func(
			isIdle bool,
			_ []error,
			vals []directive.AttachedValue,
		) {
			running := false
			if isIdle {
				for _, val := range vals {
					if _, ok := val.GetValue().(bldr_plugin.RunningPlugin); ok {
						running = true
						break
					}
				}
			}
			c.loadedPlugins.SetPluginState(pluginID, running, isIdle)
			if running {
				releasePrevious()
			}
		})
		// Record the new plugin reference.
		refs[pid] = pluginReference{
			ref:             ref,
			releaseState:    releaseState,
			manifestKeys:    keys,
			manifests:       admitted,
			replaced:        replaced,
			releasePrevious: releasePrevious,
		}
	}

	// Stop watching the roots no load specifies any longer.
	loads.gate.prune()
}

// markBindingsStale makes the next reconcileProcesses reread the bindings.
func (c *Controller) markBindingsStale() {
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		c.bindingsStale = true
	})
}

// reconcileProcesses starts and stops processes to match the Space's process
// bindings. Every World change reaches it, but its inputs are the binding
// store, which signals NotifyChanged, and the existence of the bound objects,
// so it rereads the bindings only when one of those changed.
func (c *Controller) reconcileProcesses(ctx context.Context, ws world.WorldState) {
	if !c.processInputsChanged(ctx, ws) {
		return
	}

	// Reread on the next World change when the bindings were not settled.
	if !c.syncProcesses(ctx, ws) {
		c.markBindingsStale()
	}
}

// processInputsChanged reports whether the process bindings were notified as
// changed or a bound object no longer exists in the World.
func (c *Controller) processInputsChanged(ctx context.Context, ws world.WorldState) bool {
	// Take the notification before reading, so a later one is not lost.
	var stale bool
	var keys []string
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		stale, keys = c.bindingsStale, c.boundKeys
		c.bindingsStale = false
	})
	if stale {
		return true
	}

	// A deleted object orphans its binding.
	refs, err := world.GetObjectRootRefsBatch(ctx, ws, keys)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(refs, func(ref *world.ObjectRootRef) bool {
		return !ref.Exists
	})
}

// syncProcesses reads process bindings from the platform-account ObjectStore
// and starts/stops processes based on their binding state. A binding whose
// World object no longer exists is deleted, and its process stops. It returns
// false when the bindings could not be read.
func (c *Controller) syncProcesses(ctx context.Context, ws world.WorldState) bool {
	// Resolve the binding store's volume and object store ids.
	le := c.GetLogger()
	conf := c.GetConfig()
	volumeID := conf.GetVolumeId()
	if volumeID == "" {
		volumeID = bldr_plugin.PluginVolumeID
	}
	objectStoreID := conf.GetObjectStoreId()
	if objectStoreID == "" {
		objectStoreID = "platform-account"
	}

	// Open the ObjectStore API for the process bindings.
	handle, _, ref, err := volume.ExBuildObjectStoreAPI(
		ctx,
		c.GetBus(),
		true,
		objectStoreID,
		volumeID,
		nil,
	)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, le, err, "failed to get object store for process bindings")
		c.reconcileProcessConfigs(le, nil)
		return false
	}
	if handle == nil || ref == nil {
		if ctx.Err() == nil {
			le.Warn("process binding object store unavailable")
		}
		c.reconcileProcessConfigs(le, nil)
		return false
	}
	defer ref.Release()

	// List the Space's process bindings and drop the orphaned ones.
	spaceID := conf.GetSpaceId()
	store := handle.GetObjectStore()
	bindings, err := process_binding.ListProcessBindings(ctx, store, spaceID)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, le, err, "failed to list process bindings")
		return false
	}
	bindings, err = c.deleteOrphanedBindings(ctx, le, ws, store, spaceID, bindings)
	if err != nil {
		warnOnErrorUnlessCanceled(ctx, le, err, "failed to delete process bindings of deleted objects")
		return false
	}

	// Build the set of desired enabled bindings keyed by objectKey, and
	// remember the bound objects.
	boundKeys := make([]string, len(bindings))
	desired := make(map[string]processConfig, len(bindings))
	for i, b := range bindings {
		boundKeys[i] = b.GetObjectKey()
		if b.GetState() == s4wave_process.ProcessBindingState_ProcessBindingState_APPROVED {
			desired[b.GetObjectKey()] = processConfig{
				typeID: b.GetTypeId(),
				ws:     ws,
			}
		}
	}

	// Reconcile the process routines with the desired bindings.
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		c.boundKeys = boundKeys
	})
	c.reconcileProcessConfigs(le, desired)
	return true
}

// deleteOrphanedBindings deletes the bindings whose World object no longer
// exists and returns the others. An approval covers one object, so a later
// object at the same key needs a new decision.
func (c *Controller) deleteOrphanedBindings(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	store kvtx.Store,
	spaceID string,
	bindings []*s4wave_process.ProcessBinding,
) ([]*s4wave_process.ProcessBinding, error) {
	// Batch-check which bindings' World objects still exist.
	keys := make([]string, len(bindings))
	for i, binding := range bindings {
		keys[i] = binding.GetObjectKey()
	}
	refs, err := world.GetObjectRootRefsBatch(ctx, ws, keys)
	if err != nil {
		return nil, err
	}

	// Delete each orphaned binding and keep the rest.
	kept := make([]*s4wave_process.ProcessBinding, 0, len(bindings))
	var deleted bool
	for i, binding := range bindings {
		if refs[i].Exists {
			kept = append(kept, binding)
			continue
		}
		if err := process_binding.DeleteProcessBinding(ctx, store, spaceID, binding); err != nil {
			return nil, err
		}
		le.WithField("object-key", binding.GetObjectKey()).Info("deleted process binding of deleted object")
		deleted = true
	}

	// Notify binding views when any binding was deleted.
	if deleted && c.bindingsChanged != nil {
		c.bindingsChanged()
	}
	return kept, nil
}

// reconcileProcessConfigs starts and stops process routines to match desired.
func (c *Controller) reconcileProcessConfigs(le *logrus.Entry, desired map[string]processConfig) {
	// Log the reconciliation inputs.
	active := c.processes.GetKeysWithData()
	le.WithField("enabled", len(desired)).WithField("active", len(active)).Debug("reconciling space processes")

	// Store the desired process configs.
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		c.processConfigs = desired
	})

	// Sync the keyed process routines with the desired object keys.
	desiredKeys := make([]string, 0, len(desired))
	for key := range desired {
		desiredKeys = append(desiredKeys, key)
	}
	added, removed := c.processes.SyncKeys(desiredKeys, false)

	// Log the stopped and started processes.
	for _, key := range removed {
		le.WithField("object-key", key).Debug("stopping process (removed or disabled)")
	}
	for _, key := range added {
		cfg := desired[key]
		le.WithField("object-key", key).WithField("type-id", cfg.typeID).Debug("starting process")
	}

	// Restart routines whose binding type changed.
	for _, entry := range c.processes.GetKeysWithData() {
		cfg, ok := desired[entry.Key]
		if !ok {
			continue
		}
		if entry.Data.typeID == cfg.typeID {
			continue
		}
		typeID := cfg.typeID
		le.WithField("object-key", entry.Key).
			WithField("type-id", typeID).
			Debug("restarting process after binding change")
		c.processes.ResetRoutine(entry.Key, func(_ string, data processConfig) bool {
			return data.typeID != typeID
		})
	}
}

// buildProcessRoutine builds the keyed process routine for one object key.
func (c *Controller) buildProcessRoutine(objectKey string) (keyed.Routine, processConfig) {
	cfg := c.getProcessConfig(objectKey)
	return func(ctx context.Context) error {
		if cfg.typeID == "" || cfg.ws == nil {
			return nil
		}
		return c.runProcess(ctx, cfg.ws, objectKey, cfg.typeID)
	}, cfg
}

// pluginBus returns the bus that receives plugin loads and serves the RPC
// services loaded plugins call: the load target when Space runs in a plugin,
// otherwise the Space's own bus.
func (c *Controller) pluginBus() bus.Bus {
	if c.loadTarget != nil {
		return c.loadTarget
	}
	return c.GetBus()
}

// getProcessConfig returns the current enabled process configuration.
func (c *Controller) getProcessConfig(objectKey string) processConfig {
	var cfg processConfig
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		cfg = c.processConfigs[objectKey]
	})
	return cfg
}

// runProcess watches the ObjectType and runs its process while the type is present.
// A withdrawn type stops the process until a replacement resolves.
func (c *Controller) runProcess(ctx context.Context, ws world.WorldState, objectKey, typeID string) error {
	// Capture the controller's bus for the object type lookup.
	b := c.GetBus()

	// Inject session peer ID, engine ID and plugin bus into the context for
	// factories.
	ctx = objecttype.WithPluginBus(ctx, c.pluginBus())
	conf := c.GetConfig()
	if spid := conf.GetSessionPeerId(); spid != "" {
		pid, err := peer.IDB58Decode(spid)
		if err == nil {
			ctx = objecttype.WithSessionPeerID(ctx, pid)
		}
	}
	var engine world.Engine
	if eid := conf.GetEngineId(); eid != "" {
		// Attach the World engine to the context for the factory.
		ctx = objecttype.WithEngineID(ctx, eid)
		busEngine := world.NewBusEngine(ctx, b, eid)
		defer busEngine.ClearContext()
		engine = busEngine
	}

	// Cancel the previous process and finish its cleanup before using a new type.
	process := routine.NewStateRoutineContainer[objecttype.ObjectType](nil)
	process.SetStateRoutine(func(ctx context.Context, ot objecttype.ObjectType) error {
		return c.executeProcess(ctx, b, engine, ws, objectKey, ot)
	})
	process.SetContext(ctx, false)
	defer func() {
		if exited, _, _ := process.SetStateRoutine(nil); exited != nil {
			<-exited
		}
	}()

	// Keep the lookup attached through idle periods and plugin rebuilds.
	_, otRef, err := bus.ExecOneOffWatchRoutine(
		ctx,
		process,
		b,
		objecttype.NewLookupObjectTypeForEngine(typeID, objecttype.EngineIDFromContext(ctx)),
	)
	if err != nil {
		return errors.Wrap(err, "lookup object type")
	}
	defer otRef.Release()

	// Preserve process completion and failure handling in the keyed routine.
	return process.WaitExited(ctx, false, nil)
}

// executeProcess creates an invoker and runs its persistent Execute stream.
func (c *Controller) executeProcess(
	ctx context.Context,
	b bus.Bus,
	engine world.Engine,
	ws world.WorldState,
	objectKey string,
	ot objecttype.ObjectType,
) error {
	// Build the process invoker with the object type's factory.
	le := c.GetLogger()
	factory := ot.GetFactory()
	invoker, cleanup, err := factory(ctx, le, b, engine, ws, objectKey)
	if err != nil {
		return errors.Wrap(err, "object type factory")
	}
	if invoker == nil {
		// Type does not support process execution.
		if cleanup != nil {
			cleanup()
		}
		return nil
	}
	if cleanup != nil {
		defer cleanup()
	}

	// Create an in-process SRPC client from the invoker.
	srv := srpc.NewServer(invoker)
	client := srpc.NewClient(srpc.NewServerPipe(srv))
	execClient := s4wave_process.NewSRPCPersistentExecutionServiceClient(client)

	// Start the persistent Execute stream.
	strm, err := execClient.Execute(ctx, &s4wave_process.ExecuteRequest{})
	if err != nil {
		return errors.Wrap(err, "execute RPC")
	}

	// Read status messages until the stream closes.
	for {
		status, err := strm.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.Wrap(err, "process stream")
		}
		le := c.GetLogger().
			WithField("object-key", objectKey).
			WithField("state", status.GetState().String())
		if errMsg := status.GetError(); errMsg != "" {
			le = le.WithField("error", errMsg)
		}
		le.Debug("process status update")
	}
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
