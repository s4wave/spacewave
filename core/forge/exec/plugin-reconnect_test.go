package space_exec

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
)

// endedPluginInvoker ends every plugin RPC without an answer, like a plugin
// whose process exits while the bridge connects to it.
type endedPluginInvoker struct{}

// InvokeMethod accepts the RPC and ends it, which the caller reads as EOF.
func (endedPluginInvoker) InvokeMethod(_, _ string, _ srpc.Stream) (bool, error) {
	return true, nil
}

// countedRef counts releases of a loaded plugin.
type countedRef struct {
	released *atomic.Int32
}

// Release counts the release.
func (r *countedRef) Release() { r.released.Add(1) }

// pluginInstances serves one plugin instance per load, repeating the last.
type pluginInstances struct {
	// instances are the servers successive loads reach.
	instances []srpc.Invoker
	// loads counts the loads.
	loads atomic.Int32
	// released counts the released loads.
	released atomic.Int32
}

// load connects to the next instance, reporting the wait as a real load does.
func (p *pluginInstances) load(_ context.Context, _ bus.Bus, _ string, onWaiting func() error) (SRPCPluginExecServiceClient, directive.Reference, error) {
	// Report the wait before the plugin is ready.
	if err := onWaiting(); err != nil {
		return nil, nil, err
	}

	// Connect to this load's instance.
	i := min(int(p.loads.Add(1)), len(p.instances)) - 1
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(p.instances[i])))
	return NewSRPCPluginExecServiceClient(client), &countedRef{released: &p.released}, nil
}

// failingExecService records each execution it receives and fails it.
type failingExecService struct {
	// runs counts the executions received.
	runs atomic.Int32
	// resp is sent before the stream ends, when set.
	resp *PluginExecResponse
	// err ends the stream.
	err error
}

// Execute records the execution and returns the configured failure.
func (s *failingExecService) Execute(context.Context, *PluginExecRequest) (*PluginExecResponse, error) {
	s.runs.Add(1)
	return s.resp, s.err
}

// ExecuteStream records the execution and returns the configured failure.
func (s *failingExecService) ExecuteStream(_ *PluginExecRequest, strm SRPCPluginExecService_ExecuteStreamStream) error {
	s.runs.Add(1)
	if s.resp != nil {
		if err := strm.Send(s.resp); err != nil {
			return err
		}
	}
	return s.err
}

// _ is a type assertion.
var _ SRPCPluginExecServiceServer = (*failingExecService)(nil)

// serveExecPlugin returns a plugin instance that serves service as its root
// resource.
func serveExecPlugin(service SRPCPluginExecServiceServer) srpc.Invoker {
	root := resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterPluginExecService(mux, service)
	})
	return resource_server.NewResourceMux(resource_server.NewResourceServer(root, "").Register)
}

// runPluginInstances runs one Execution with an attached World against plugin
// through the production Execution controller, checks that it released every
// load, and returns the completed Execution with its World.
func runPluginInstances(t *testing.T, plugin *pluginInstances) (*forge_execution.Execution, world.WorldState) {
	// Bind the bridge to the plugin's instances.
	t.Helper()
	registry := NewRegistry()
	registry.Register(PluginExecConfigID, newPluginExecHandler(nil, plugin.load))
	tb, peerID := setupIntegrationTest(t, registry)

	// Create an Execution that attaches the World.
	conf := &PluginExecConfig{PluginId: "example-plugin", ControllerId: "example-controller", AttachWorld: true}
	configData, err := conf.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	const execKey = "exec/reconnect"
	createTestExecution(t, t.Context(), tb.WorldState, peerID, execKey, PluginExecConfigID, configData)

	// Run it to completion.
	ex := runTestExecution(t, tb, execKey, peerID)
	if loads, released := plugin.loads.Load(), plugin.released.Load(); loads != released {
		t.Fatalf("execution released %d of %d plugin loads", released, loads)
	}
	return ex, tb.WorldState
}

// TestPluginExecReconnectsWhenPluginEndsBeforeExecution redeploys the plugin
// while the bridge opens its Resource client. The Execution moves to the next
// instance and succeeds, with no wait left on it.
func TestPluginExecReconnectsWhenPluginEndsBeforeExecution(t *testing.T) {
	// End the first instance during the open and serve the second.
	plugin := &pluginInstances{instances: []srpc.Invoker{endedPluginInvoker{}, serveExecPlugin(&attachedWorldService{})}}
	ex, ws := runPluginInstances(t, plugin)

	// The Execution succeeded on the second instance.
	if !ex.GetResult().IsSuccessful() {
		t.Fatalf("execution failed: %s", ex.GetResult().GetFailError())
	}
	if loads := plugin.loads.Load(); loads != 2 {
		t.Fatalf("plugin loaded %d times, want 2", loads)
	}
	if waiting := ex.GetWaiting().GetPluginId(); waiting != "" {
		t.Fatalf("completed execution still waits for plugin %q", waiting)
	}

	// The second instance wrote its result to the attached World.
	found, err := ws.HasObject(t.Context(), "plugin/result")
	if err != nil || !found {
		t.Fatalf("plugin result found=%v: %v", found, err)
	}
}

// TestPluginExecFailsWhenPluginKeepsEnding checks that an Execution stops after
// its bounded attempts and reports the last connection failure.
func TestPluginExecFailsWhenPluginKeepsEnding(t *testing.T) {
	// End every instance during the open.
	plugin := &pluginInstances{instances: []srpc.Invoker{endedPluginInvoker{}}}
	ex, _ := runPluginInstances(t, plugin)

	// The Execution failed once its attempts ran out. The instance can end
	// before or after the bridge sends its first message, so the error may name
	// either step.
	if ex.GetResult().IsSuccessful() {
		t.Fatal("execution succeeded without a plugin")
	}
	if loads := plugin.loads.Load(); loads != pluginConnectAttempts {
		t.Fatalf("plugin loaded %d times, want %d", loads, pluginConnectAttempts)
	}
	// The plugin may end before the bridge sends or before it receives.
	failError := ex.GetResult().GetFailError()
	for _, want := range []string{"example-plugin", "5 attempts", "connect plugin execution resources: ", "resource client init: "} {
		if !strings.Contains(failError, want) {
			t.Fatalf("fail error %q does not contain %q", failError, want)
		}
	}
}

// TestPluginExecNeverRepeatsReceivedExecution checks that a plugin that received
// the execution runs it once, even when its failure reads like a disconnect.
func TestPluginExecNeverRepeatsReceivedExecution(t *testing.T) {
	const disconnect = "receive resource client init: EOF"
	for name, service := range map[string]*failingExecService{
		"step reports failure":           {resp: &PluginExecResponse{Error: "step failed"}},
		"step reports a disconnect":      {resp: &PluginExecResponse{Error: disconnect}},
		"plugin ends before a response":  {},
		"stream fails before a response": {err: errors.New(disconnect)},
	} {
		t.Run(name, func(t *testing.T) {
			// Run the Execution on a plugin that receives it and fails.
			plugin := &pluginInstances{instances: []srpc.Invoker{serveExecPlugin(service)}}
			ex, _ := runPluginInstances(t, plugin)

			// The Execution failed after one load and one run.
			if ex.GetResult().IsSuccessful() {
				t.Fatal("failed step succeeded")
			}
			if loads, runs := plugin.loads.Load(), service.runs.Load(); loads != 1 || runs != 1 {
				t.Fatalf("plugin loaded %d times and ran %d times, want once each: %s", loads, runs, ex.GetResult().GetFailError())
			}
		})
	}
}
