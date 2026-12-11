package space_exec

import (
	"context"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestPluginExecReceivesFlowgraphActivationHandle proves that a plugin exec
// running a Flowgraph Step receives its run_object_key and task_object_key
// directly on PluginExecRequest without scanning Flowgraph runs.
func TestPluginExecReceivesFlowgraphActivationHandle(t *testing.T) {
	// Register a real plugin RPC service that captures decoded requests.
	service := &executionContextService{requests: make(chan *PluginExecRequest, 1)}
	root := resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterPluginExecService(mux, service)
	})
	server := resource_server.NewResourceServer(root, "")
	mux := resource_server.NewResourceMux(server.Register, func(mux srpc.Mux) error {
		return SRPCRegisterPluginExecService(mux, service)
	})
	client := NewSRPCPluginExecServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	registry := NewRegistry()
	registry.Register(PluginExecConfigID, newPluginExecHandler(nil, func(context.Context, bus.Bus, string, func() error) (SRPCPluginExecServiceClient, directive.Reference, error) {
		return client, nil, nil
	}))
	tb, peerID := setupIntegrationTest(t, registry)

	// Store a FlowgraphActivationContext block and create the Execution in one write tx.
	const wantRunKey = "flowgraph/demo/run-1"
	const wantTaskKey = "flowgraph/demo/run-1/job/task-7"
	conf := &PluginExecConfig{
		PluginId:         "example-plugin",
		ControllerId:     "example-controller",
		ControllerConfig: []byte{1, 2, 3},
	}
	configData, err := conf.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	const execKey = "exec/plugin-flowgraph-handle"
	if err := world.ExecTransaction(t.Context(), tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		ref, err := world.AccessObject(ctx, ws.AccessWorldState, nil, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_flowgraph.FlowgraphActivationContext{
				RunKey:       wantRunKey,
				ActivationId: wantTaskKey,
				Key:          "item-1",
			}, true)
			return nil
		})
		if err != nil {
			return err
		}
		createTestExecutionWithValueSet(t, ctx, ws, peerID, execKey, PluginExecConfigID, configData, &forge_target.ValueSet{
			Inputs: []*forge_value.Value{
				forge_value.NewValueWithBlockRef(s4wave_flowgraph.ActivationContextInputName, ref.GetRootRef()),
			},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Confirm the plugin receives both run_object_key and task_object_key directly.
	assertComplete(t, runTestExecution(t, tb, execKey, peerID))
	req := <-service.requests
	if req.GetRunObjectKey() != wantRunKey || req.GetTaskObjectKey() != wantTaskKey {
		t.Fatalf("activation handle = (%q, %q), want (%q, %q)", req.GetRunObjectKey(), req.GetTaskObjectKey(), wantRunKey, wantTaskKey)
	}
}
