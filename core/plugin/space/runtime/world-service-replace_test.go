//go:build !js

package plugin_space_runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	bus_bridge "github.com/aperturerobotics/controllerbus/bus/bridge"
	"github.com/aperturerobotics/controllerbus/controller"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_space "github.com/s4wave/spacewave/core/plugin/space"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// replacedEngineID is the engine replacingController serves.
const replacedEngineID = "replaced-engine"

// retiringEngine is an engine that refuses transactions once it retired.
type retiringEngine struct {
	world.Engine
	// retired is closed when a successor replaces the engine.
	retired chan struct{}
}

// NewTransaction opens a transaction unless the engine retired.
func (e *retiringEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	select {
	case <-e.retired:
		return nil, world.ErrEngineRetired
	default:
		return e.Engine.NewTransaction(ctx, write)
	}
}

// replacingController serves one World through engines it replaces, as a Space
// does when a removed member changes its block key.
type replacingController struct {
	base world.Engine
	// serving is the engine lookups resolve to.
	serving atomic.Pointer[retiringEngine]
}

// replace retires the serving engine, if any, for a new one.
func (c *replacingController) replace() {
	if prev := c.serving.Swap(&retiringEngine{Engine: c.base, retired: make(chan struct{})}); prev != nil {
		close(prev.retired)
	}
}

// GetControllerInfo returns information about the controller.
func (c *replacingController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/replacing-world", controller.MustParseVersion("0.0.1"), "")
}

// Execute does nothing.
func (c *replacingController) Execute(context.Context) error { return nil }

// Close does nothing.
func (c *replacingController) Close() error { return nil }

// HandleDirective resolves lookups of the engine.
func (c *replacingController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if d, ok := di.GetDirective().(world.LookupWorldEngine); ok && d.LookupWorldEngineID() == replacedEngineID {
		return directive.R(world.NewWorldEngineResolver(c))
	}
	return nil, nil
}

// GetWorldEngine returns the serving engine.
func (c *replacingController) GetWorldEngine(context.Context) (world.Engine, error) {
	return c.serving.Load(), nil
}

// AcquireWorldEngine returns the serving engine, which needs no hold.
func (c *replacingController) AcquireWorldEngine(context.Context) (world.Engine, func(), error) {
	return c.serving.Load(), func() {}, nil
}

// WaitWorldEngineReplaced waits until eng retired.
func (c *replacingController) WaitWorldEngineReplaced(ctx context.Context, eng world.Engine) error {
	select {
	case <-eng.(*retiringEngine).retired:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// _ is a type assertion
var _ world.ReplacingController = (*replacingController)(nil)

// TestWorldServiceFollowsReplacedEngine checks that a plugin holding the Space
// World keeps reading it after the Space replaces its engine.
func TestWorldServiceFollowsReplacedEngine(t *testing.T) {
	// Serve a World whose engine the test replaces.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	space := &replacingController{base: tb.Engine}
	space.replace()
	addTestController(t, tb.Bus, space)

	// Serve it to a plugin through the generation and the plugin host.
	child, _, err := controllerbus_core.NewCoreBus(ctx, tb.Logger)
	if err != nil {
		t.Fatal(err)
	}
	addTestController(t, child, bus_bridge.NewBusBridge(tb.Bus, bridgeFilter(&plugin_space.Config{EngineId: replacedEngineID}, nil)))
	addTestController(t, child, newWorldService(tb.Logger, child, replacedEngineID, ""))
	pluginBus, _, err := controllerbus_core.NewCoreBus(ctx, tb.Logger)
	if err != nil {
		t.Fatal(err)
	}
	host := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux(bifrost_rpc.NewInvoker(child, bldr_plugin.PluginServerID("test-plugin", ""), true)))))
	info := controller.NewInfo("test/plugin-host", controller.MustParseVersion("0.0.1"), "")
	addTestController(t, pluginBus, bifrost_rpc.NewClientController(tb.Logger, pluginBus, info, host, []string{bldr_plugin.HostServiceIDPrefix}))
	addTestController(t, pluginBus, sdk_world_engine.NewSpaceWorldController(pluginBus))
	engine, _, engineRef, err := world.ExLookupWorldEngine(ctx, pluginBus, false, replacedEngineID, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engineRef.Release)

	// Read through the first engine and through two successors.
	for i := range 3 {
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("read after %d replacements: %v", i, err)
		}
		if _, err := tx.GetSeqno(ctx); err != nil {
			t.Fatalf("read after %d replacements: %v", i, err)
		}
		tx.Discard()
		space.replace()
	}
}
