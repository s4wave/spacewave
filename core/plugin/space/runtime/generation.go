package plugin_space_runtime

import (
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	bus_bridge "github.com/aperturerobotics/controllerbus/bus/bridge"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	bldr_core "github.com/s4wave/spacewave/bldr/core"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	plugin_host_default "github.com/s4wave/spacewave/bldr/plugin/host/default"
	plugin_host_scheduler "github.com/s4wave/spacewave/bldr/plugin/host/scheduler"
	"github.com/s4wave/spacewave/bldr/storage"
	storage_controller "github.com/s4wave/spacewave/bldr/storage/controller"
	plugin_space "github.com/s4wave/spacewave/core/plugin/space"
	volume_rpc_server "github.com/s4wave/spacewave/db/volume/rpc/server"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"github.com/sirupsen/logrus"
)

// Generation is one running instance of the Space plugin runtime: an isolated
// child bus with the Space plugin scheduler and plugin/space controller.
//
// A generation ends when its composition fails or its last mount is released.
// The scheduler reconciles host changes within the running generation.
type Generation struct {
	// bus is the isolated child bus.
	bus bus.Bus
	// loadBus is the bus that receives the Space's plugin loads: the parent bus
	// when the Space runs inside a plugin, and bus otherwise.
	loadBus bus.Bus
	// scheduler schedules the Space plugins on bus.
	scheduler *plugin_host_scheduler.Controller
	// space runs the Space plugins and process bindings on bus.
	space *plugin_space.Controller
	// pluginStatus holds the status rows of the Space's plugins.
	pluginStatus *ccontainer.CContainer[*bldr_plugin.PluginStatusSnapshot]
	// terminal receives the first error that ends the generation.
	terminal chan error
	// done is closed after the generation is released.
	done chan struct{}
	// releases holds functions that undo the startup steps. release runs
	// them in reverse order.
	releases []func()
	// cancel cancels the generation context.
	cancel context.CancelFunc
}

// startGeneration starts one generation of the Space plugin runtime on a child
// bus of parent. plugin/space loads the account plugins alongside the Space's,
// keeps only the plugins for which demanded returns true, loads the plugins
// replayPlugins returns even when the Space no longer lists them, and calls
// bindingsChanged after it deletes a process binding.
func startGeneration(
	ctx context.Context,
	parent bus.Bus,
	le *logrus.Entry,
	conf *Config,
	demanded func(pluginID string) bool,
	accountPlugins func() []string,
	replayPlugins func() []string,
	bindingsChanged func(),
) (*Generation, error) {
	// Build the generation with its own cancelable context.
	ctx, cancel := context.WithCancel(ctx)
	g := &Generation{
		pluginStatus: ccontainer.NewCContainerVT(&bldr_plugin.PluginStatusSnapshot{}),
		terminal:     make(chan error, 1),
		done:         make(chan struct{}),
		cancel:       cancel,
	}

	// Start it, undoing the completed steps on failure.
	appPluginIDs := canonicalPluginIDs(conf.GetAppPluginIds())
	if err := g.start(ctx, parent, le, conf.GetSpace(), appPluginIDs, demanded, accountPlugins, replayPlugins, bindingsChanged); err != nil {
		g.release()
		return nil, err
	}
	return g, nil
}

// GetBus returns the isolated child bus of the generation.
func (g *Generation) GetBus() bus.Bus {
	return g.bus
}

// GetScheduler returns the Space plugin scheduler.
func (g *Generation) GetScheduler() *plugin_host_scheduler.Controller {
	return g.scheduler
}

// ReconcilePlugins wakes plugin loading and rereads process bindings after
// the runtime's external inputs change.
func (g *Generation) ReconcilePlugins() {
	g.space.NotifyChanged()
}

// ObserveRegistration reports whether plugins are still registering and a
// channel closed when their registration state changes.
func (g *Generation) ObserveRegistration() (bool, <-chan struct{}) {
	return g.space.GetRegistrationPendingAndWaitCh()
}

// ObserveLoadedPlugins returns loaded plugin IDs and their next change channel.
func (g *Generation) ObserveLoadedPlugins() ([]string, <-chan struct{}) {
	return g.space.GetLoadedPluginIDsAndWaitCh()
}

// ObserveRequestedPlugins returns requested plugin IDs and their next change channel.
func (g *Generation) ObserveRequestedPlugins() ([]string, <-chan struct{}) {
	return g.space.GetRequestedPluginIDsAndWaitCh()
}

// WatchAwaitingApproval reports which requested plugins wait for device approval
// until ctx ends or the scheduler lookup fails.
func (g *Generation) WatchAwaitingApproval(ctx context.Context, pluginIDs []string, cb func([]string)) error {
	return g.space.WatchAwaitingApproval(ctx, pluginIDs, cb)
}

// ObserveUnadmittedInstalls returns the plugins that wait for this device to
// approve a build, by plugin ID, and a channel that closes when the list
// changes.
func (g *Generation) ObserveUnadmittedInstalls() (map[string]*plugin_space.UnadmittedInstall, <-chan struct{}) {
	return g.space.GetUnadmittedInstallsAndWaitCh()
}

// Done returns a channel closed after the generation is released.
func (g *Generation) Done() <-chan struct{} {
	return g.done
}

// AttachController installs a temporary controller on the generation's child bus.
// The caller releases the returned route when its attachment ends.
// A failed installation on a released generation returns nil, nil for retry.
func (g *Generation) AttachController(ctx context.Context, ctrl controller.Controller) (func(), error) {
	// Install the route without making its failure end the generation.
	release, err := g.bus.AddController(ctx, ctrl, nil)
	if err == nil {
		return release, nil
	}

	// Retry a route whose generation finished during installation.
	select {
	case <-g.done:
		return nil, nil
	default:
		return nil, err
	}
}

// WaitForReleaseOr waits for release, event, or one of the caller's stop signals.
// Nil channels disable their cases. Simultaneous signals have no priority.
// Release returns true, -1. The event returns false, -1.
// A caller stop returns false and its index in stops.
func (g *Generation) WaitForReleaseOr(event <-chan struct{}, stops [4]<-chan struct{}) (bool, int) {
	select {
	case <-g.done:
		return true, -1
	case <-event:
		return false, -1
	case <-stops[0]:
		return false, 0
	case <-stops[1]:
		return false, 1
	case <-stops[2]:
		return false, 2
	case <-stops[3]:
		return false, 3
	}
}

// ObserveHosts reads the generation's plugin hosts and their next change waiter.
func (g *Generation) ObserveHosts() ([]plugin_host.PluginHost, func(context.Context) error, error) {
	return g.scheduler.GetHostState()
}

// RestartPlugin ends the execution of one of the Space's plugins, so the
// scheduler that runs it starts it again. When the Space runs inside a plugin,
// that scheduler is the parent's. It returns false when no load of the Space
// holds the plugin.
func (g *Generation) RestartPlugin(ctx context.Context, pluginID, instanceKey string) (bool, error) {
	// Find the schedulers on the bus that receives the Space's loads.
	schedulers, _, ref, err := bus.ExecCollectValues[bldr_plugin.LookupPluginSchedulerValue](
		ctx, g.loadBus, bldr_plugin.NewLookupPluginScheduler(), false, nil,
	)
	if err != nil {
		return false, err
	}
	defer ref.Release()

	// Restart the plugin on the one that holds this Space's load.
	for _, scheduler := range schedulers {
		loaded, err := scheduler.RestartPlugin(ctx, pluginID, instanceKey)
		if loaded || err != nil {
			return loaded, err
		}
	}
	return false, nil
}

// start builds the child bus, bridges the parent infrastructure into it, and
// starts the scheduler and plugin/space controller.
func (g *Generation) start(
	ctx context.Context,
	parent bus.Bus,
	le *logrus.Entry,
	conf *plugin_space.Config,
	appPluginIDs []string,
	demanded func(pluginID string) bool,
	accountPlugins func() []string,
	replayPlugins func() []string,
	bindingsChanged func(),
) error {
	// Build the isolated child bus.
	child, resolver, err := bldr_core.NewCoreBus(ctx, le)
	if err != nil {
		return err
	}
	g.bus = child
	g.loadBus = child
	if conf.GetHostPluginId() != "" {
		g.loadBus = parent
	}

	// plugin/space fetches manifests from the parent and, when the Space
	// selects a host plugin, loads its plugins through the parent. App
	// plugins always load from the parent through the bridge.
	resolver.AddFactory(volume_rpc_server.NewFactory(child))
	factoryOpts := []plugin_space.FactoryOption{
		plugin_space.WithManifestSource(parent),
		plugin_space.WithPluginDemand(demanded),
		plugin_space.WithAccountPlugins(accountPlugins),
		plugin_space.WithReplayPlugins(replayPlugins),
		plugin_space.WithProcessBindingsChanged(bindingsChanged),
	}
	if conf.GetHostPluginId() != "" {
		factoryOpts = append(factoryOpts, plugin_space.WithLoadTarget(parent))
	}
	resolver.AddFactory(plugin_space.NewFactory(child, factoryOpts...))
	if err := g.addController(ctx, child, bus_bridge.NewBusBridge(parent, bridgeFilter(conf, appPluginIDs))); err != nil {
		return err
	}

	// Serve the Space's World and CrossSpaceBridge to its plugins through their host.
	allowedHostServices := []string{sdk_world_engine.SpaceWorldServiceID}
	if engineID := conf.GetEngineId(); engineID != "" {
		var sessionPeerID peer.ID
		if id := conf.GetSessionPeerId(); id != "" {
			if sessionPeerID, err = peer.IDB58Decode(id); err != nil {
				return errors.Wrap(err, "session peer id")
			}
		}
		if err := g.addController(ctx, child, newWorldService(le, child, engineID, sessionPeerID)); err != nil {
			return err
		}
		if sourceAddr, ok := spaceAddressFromEngineID(engineID); ok {
			if err := g.addController(ctx, child, newCrossSpaceBridgeService(le, parent, sourceAddr, nil, nil)); err != nil {
				return err
			}
			allowedHostServices = append(allowedHostServices, s4wave_space_bridge.CrossSpaceBridgeServiceID)
		}
	}

	// Store plugin state in the daemon host storage.
	if storageID := conf.GetHostStorageId(); storageID != "" {
		if err := g.addStorage(ctx, parent, child, resolver, storageID); err != nil {
			return err
		}
	}

	// Configure the scheduler for this installation.
	schedulerConf := plugin_host_default.NewSchedulerConfig(
		conf.GetSpaceId(),
		conf.GetEngineId(),
		bldr_plugin.PluginVolumeID,
		bldr_plugin.PluginVolumeID,
		conf.GetSessionPeerId(),
		true,
		true,
		true,
	)
	schedulerConf.HostStorageId = conf.GetHostStorageId()
	schedulerConf.ExternalPluginIds = appPluginIDs
	schedulerConf.AllowedHostServiceIds = allowedHostServices

	// A Space lists plugins any member can specify, so each root runs only
	// once the release, the development build or the device's person admits
	// it.
	schedulerConf.RequireAdmission = true
	if err := schedulerConf.Validate(); err != nil {
		return err
	}

	// Start the scheduler and expose it to the parent. A Space that runs
	// its own plugins also answers the parent's loads of its installation.
	// A Space hosted in a plugin sends those loads to the parent, which
	// answers them.
	scheduler := plugin_host_scheduler.NewControllerWithHostBus(le, child, parent, schedulerConf)
	if err := g.addController(ctx, child, scheduler); err != nil {
		return err
	}
	g.scheduler = scheduler
	loadInstanceKey := schedulerConf.GetInstanceKey()
	if conf.GetHostPluginId() != "" {
		loadInstanceKey = ""
	}
	if err := g.addController(ctx, parent, bus_bridge.NewBusBridge(child, parentFilter(loadInstanceKey, appPluginIDs))); err != nil {
		return err
	}

	// Start the Space plugins and process bindings.
	space, _, spaceRef, err := plugin_space.StartControllerWithConfig(ctx, child, conf, nil)
	if err != nil {
		return err
	}
	g.releases = append(g.releases, spaceRef.Release)
	g.space = space

	// Follow the plugins' status on the bus that receives their loads.
	go g.followPluginStatus(ctx, le, g.loadBus, conf.GetSpaceId())
	return nil
}

// addController adds ctrl to b for the generation lifetime.
func (g *Generation) addController(ctx context.Context, b bus.Bus, ctrl controller.Controller) error {
	// Attach the controller and report failures that end the Space generation.
	release, err := b.AddController(ctx, ctrl, func(err error) {
		if err != nil && ctx.Err() == nil {
			g.reportTerminal(errors.Wrap(err, "Space runtime controller failed"))
		}
	})
	if err != nil {
		return err
	}

	// Retain controller removal for generation shutdown.
	g.releases = append(g.releases, release)

	return nil
}

// addStorage runs the daemon storage storageID on the child bus.
func (g *Generation) addStorage(
	ctx context.Context,
	parent bus.Bus,
	child bus.Bus,
	resolver *static.Resolver,
	storageID string,
) error {
	// Resolve host storage and retain its reference for the generation.
	selected, _, selectedRef, err := bus.ExecWaitValue[storage.LookupStorageValue](
		ctx,
		parent,
		storage.NewLookupStorage(storageID),
		bus.ReturnIfIdle(true),
		nil,
		nil,
	)
	if err != nil {
		return err
	}
	if selectedRef == nil {
		return errors.Errorf("host storage %q not found", storageID)
	}
	g.releases = append(g.releases, selectedRef.Release)

	// Expose the selected storage factories on the child bus.
	selected.AddFactories(child, resolver)

	return g.addController(ctx, child, storage_controller.BuildStorageController(
		storageID,
		[]storage.Storage{selected},
		controller.NewInfo("space/storage", controller.MustParseVersion("0.0.1"), "Space plugin storage"),
	))
}

// reportTerminal ends the generation with err. Only the first error is kept.
func (g *Generation) reportTerminal(err error) {
	select {
	case g.terminal <- err:
	default:
	}
}

// wait blocks until the generation ends and returns the reason.
func (g *Generation) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return context.Canceled
	case err := <-g.terminal:
		return err
	}
}

// release undoes the startup steps in reverse order and closes done.
func (g *Generation) release() {
	for _, release := range slices.Backward(g.releases) {
		release()
	}
	g.cancel()
	close(g.done)
}
