package plugin_host_scheduler

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	"github.com/sirupsen/logrus"
)

func TestPluginInstanceWaitsForInitialCapabilityRegistration(t *testing.T) {
	// Build a controller and an instance still pending initial registration.
	le := logrus.NewEntry(logrus.New())
	ctrl := &Controller{}
	instance := &pluginInstance{
		c:                ctrl,
		le:               le,
		pluginID:         "test-plugin",
		runningPluginCtr: ccontainer.NewCContainer[bldr_plugin.RunningPlugin](nil),
		pluginLoadStateCtr: ccontainer.NewCContainer(
			bldr_plugin.NewPluginLoadState(
				nil,
				bldr_plugin.InitialCapabilityRegistrationPending,
			),
		),
	}

	// Connect an RPC client while registration is pending.
	instance.beginInitialCapabilityRegistration()
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux())))
	instance.updateRpcClient(client)
	if running := instance.runningPluginCtr.GetValue(); running != nil {
		t.Fatal("RPC-connected plugin reported running before initial registration")
	}
	state := instance.pluginLoadStateCtr.GetValue()
	if state.GetRpcClient() == nil {
		t.Fatal("expected RPC client during initial registration")
	}
	if state.GetInitialCapabilityRegistrationState() != bldr_plugin.InitialCapabilityRegistrationPending {
		t.Fatalf("registration state = %v, want pending", state.GetInitialCapabilityRegistrationState())
	}

	// Completing registration publishes the running plugin.
	instance.finishInitialCapabilityRegistration(true)
	if running := instance.runningPluginCtr.GetValue(); running == nil {
		t.Fatal("plugin did not report running after initial registration")
	}
	state = instance.pluginLoadStateCtr.GetValue()
	if state.GetInitialCapabilityRegistrationState() != bldr_plugin.InitialCapabilityRegistrationComplete {
		t.Fatalf("registration state = %v, want complete", state.GetInitialCapabilityRegistrationState())
	}
}

// loadPluginValuesHandler collects RunningPlugin values emitted by the
// LoadPlugin resolver.
type loadPluginValuesHandler struct {
	mtx    sync.Mutex
	nextID uint32
	values map[uint32]bldr_plugin.RunningPlugin
	idle   bool
	// idleGap is set once the last value was removed while the resolver was
	// idle: a lookup joining there would find no plugin.
	idleGap bool
}

// newLoadPluginValuesHandler returns a handler that holds no value.
func newLoadPluginValuesHandler() *loadPluginValuesHandler {
	return &loadPluginValuesHandler{values: make(map[uint32]bldr_plugin.RunningPlugin)}
}

func (h *loadPluginValuesHandler) AddValue(v directive.Value) (uint32, bool) {
	// Store only RunningPlugin values under a new id.
	running, ok := v.(bldr_plugin.RunningPlugin)
	if !ok {
		return 0, false
	}
	h.mtx.Lock()
	defer h.mtx.Unlock()
	h.nextID++
	h.values[h.nextID] = running
	return h.nextID, true
}

func (h *loadPluginValuesHandler) RemoveValue(id uint32) (directive.Value, bool) {
	// Remove the value by id.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	v, found := h.values[id]
	if !found {
		return nil, false
	}
	delete(h.values, id)
	h.idleGap = h.idleGap || (h.idle && len(h.values) == 0)
	return v, true
}

func (h *loadPluginValuesHandler) CountValues(allResolvers bool) int {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	return len(h.values)
}

func (h *loadPluginValuesHandler) ClearValues() []uint32 {
	// Clear every value, noting a removal while idle.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	ids := slices.Sorted(maps.Keys(h.values))
	clear(h.values)
	h.idleGap = h.idleGap || (h.idle && len(ids) != 0)
	return ids
}

func (h *loadPluginValuesHandler) MarkIdle(idle bool) {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	h.idle = idle
}

func (h *loadPluginValuesHandler) AddValueRemovedCallback(uint32, func()) func() {
	return func() {}
}

func (h *loadPluginValuesHandler) AddResolver(directive.Resolver, func()) func() {
	return func() {}
}

func (h *loadPluginValuesHandler) AddResolverRemovedCallback(func()) func() {
	return func() {}
}

// settled waits until the resolver has handled every published load state,
// then returns the values it holds and whether it is idle. The caller runs in
// a synctest bubble.
func (h *loadPluginValuesHandler) settled() ([]bldr_plugin.RunningPlugin, bool) {
	synctest.Wait()
	h.mtx.Lock()
	defer h.mtx.Unlock()
	return slices.Collect(maps.Values(h.values)), h.idle
}

// startLoadPluginResolver resolves LoadPlugin for a new instance against a
// value handler until the test ends, and checks that the resolver then exits
// cleanly. The caller runs in a synctest bubble.
func startLoadPluginResolver(t *testing.T) (*pluginInstance, *loadPluginValuesHandler) {
	// Build the controller.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	ctrl := &Controller{
		le:   le,
		conf: &Config{},
	}
	ctrl.pluginInstances = keyed.NewKeyedRefCountWithLogger(ctrl.newPluginInstance, le)

	// Add a LoadPlugin reference and take the created instance.
	_, relRef := ctrl.AddPluginReference("test-plugin", "")
	t.Cleanup(relRef)
	instance, ok := ctrl.pluginInstances.GetKey(pluginReference{pluginID: "test-plugin"})
	if !ok {
		t.Fatal("plugin instance was not created for LoadPlugin reference")
	}

	// Resolve LoadPlugin against a value handler.
	handler := newLoadPluginValuesHandler()
	resolver := bldr_plugin_host.NewLoadPluginResolver(ctrl, bldr_plugin.NewLoadPlugin("test-plugin"), "")
	ctx, ctxCancel := context.WithCancel(t.Context())
	resolveDone := make(chan error, 1)
	go func() { resolveDone <- resolver.Resolve(ctx, handler) }()

	// Stop the resolver when the test ends.
	t.Cleanup(func() {
		ctxCancel()
		if err := <-resolveDone; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("resolver returned %v, want context canceled", err)
		}
	})
	return instance, handler
}

// TestLoadPluginResolverWaitsForWorkerRpcConnection resolves the LoadPlugin
// directive through the host resolver and proves a RunningPlugin value is
// withheld until the worker RPC connection and initial capability
// registration complete.
func TestLoadPluginResolverWaitsForWorkerRpcConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// No RunningPlugin value exists before the worker connects.
		instance, handler := startLoadPluginResolver(t)
		if vals, idle := handler.settled(); len(vals) != 0 || idle {
			t.Fatalf("before worker connection: vals=%d idle=%v, want 0 and false", len(vals), idle)
		}

		// Worker RPC connected but registration is still in flight: no value yet.
		client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux())))
		instance.updateRpcClient(client)
		if vals, idle := handler.settled(); len(vals) != 0 || idle {
			t.Fatalf("before initial registration: vals=%d idle=%v, want 0 and false", len(vals), idle)
		}

		// Completing registration publishes the running plugin with the client.
		instance.finishInitialCapabilityRegistration(true)
		vals, idle := handler.settled()
		if len(vals) != 1 || !idle || vals[0].GetRpcClient() != client {
			t.Fatalf("completed load: vals=%d idle=%v, want the worker RPC client and true", len(vals), idle)
		}

		// A replacement connection replaces the published value.
		client = srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux())))
		instance.updateRpcClient(client)
		vals, idle = handler.settled()
		if len(vals) != 1 || !idle || vals[0].GetRpcClient() != client {
			t.Fatalf("replaced connection: vals=%d idle=%v, want the new RPC client and true", len(vals), idle)
		}

		// Worker disconnect clears the published value and marks the resolver idle.
		instance.updateRpcClient(nil)
		if vals, idle := handler.settled(); len(vals) != 0 || !idle {
			t.Fatalf("worker disconnect: vals=%d idle=%v, want 0 and true", len(vals), idle)
		}

		// A lookup that joined during either change must not have found an idle
		// directive without the plugin.
		if handler.idleGap {
			t.Fatal("resolver removed its RunningPlugin while idle")
		}
	})
}

// TestLoadPluginResolverIdleWhileSettledOrBudgetExhausted proves that an
// unrunning plugin settled by admission wait/refusal or startup wait budget
// exhaustion marks LoadPlugin idle (so Space capability lookups do not wedge),
// while preserving an already-running worker and still publishing a late start.
func TestLoadPluginResolverIdleWhileSettledOrBudgetExhausted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Settling an unrunning load (e.g., awaiting approval) marks the resolver
		// idle with no RunningPlugin value.
		instance, handler := startLoadPluginResolver(t)
		instance.settleUnrunningLoad()
		if vals, idle := handler.settled(); len(vals) != 0 || !idle {
			t.Fatalf("settled unrunning load: vals=%d idle=%v, want 0 and true", len(vals), idle)
		}

		// Starting a new pass resets to pending (non-idle); exhausting the startup
		// wait budget marks the unpinned LoadPlugin resolver idle again.
		instance.beginInitialCapabilityRegistration()
		if vals, idle := handler.settled(); len(vals) != 0 || idle {
			t.Fatalf("pending registration: vals=%d idle=%v, want 0 and false", len(vals), idle)
		}
		instance.markStartupWaitBudgetExhausted(0)
		if vals, idle := handler.settled(); len(vals) != 0 || !idle {
			t.Fatalf("budget-exhausted load: vals=%d idle=%v, want 0 and true", len(vals), idle)
		}

		// A plugin that finishes registration later still publishes RunningPlugin.
		client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux())))
		instance.updateRpcClient(client)
		instance.finishInitialCapabilityRegistration(true)
		if vals, idle := handler.settled(); len(vals) != 1 || !idle {
			t.Fatalf("completed load: vals=%d idle=%v, want 1 and true", len(vals), idle)
		}

		// A subsequent settleUnrunningLoad must not disturb the running worker.
		instance.settleUnrunningLoad()
		if vals, idle := handler.settled(); len(vals) != 1 || !idle || vals[0].GetRpcClient() != client {
			t.Fatalf("settled running load: vals=%d idle=%v, want the running worker and true", len(vals), idle)
		}
	})
}
