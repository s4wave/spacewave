//go:build !js

package s4wave_flowgraph_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// lateNodeTypeID is the node type a plugin supplies part way through the test.
const lateNodeTypeID = "test/late"

// lateNodeType is a node type without ports or controllers.
type lateNodeType struct{}

// GetDisplayName returns the name shown for the node type.
func (lateNodeType) GetDisplayName() string { return "Late" }

// GetPorts returns no ports.
func (lateNodeType) GetPorts() []*flowgraph.FlowgraphPort { return nil }

// GetConfigIDs returns no config IDs.
func (lateNodeType) GetConfigIDs() []string { return nil }

// Compile returns no controllers.
func (lateNodeType) Compile(context.Context, *flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	return nil, nil
}

// lateController supplies lateNodeType while it is on the bus.
type lateController struct{}

// GetControllerInfo describes the controller.
func (lateController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/late-node-type", controller.MustParseVersion("0.0.1"), "supplies the late node type")
}

// Execute returns at once, since the controller only answers lookups.
func (lateController) Execute(context.Context) error { return nil }

// HandleDirective answers a lookup of the late node type.
func (lateController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(flowgraph.LookupFlowgraphNodeType)
	if !ok || dir.LookupFlowgraphNodeTypeID() != lateNodeTypeID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]flowgraph.LookupFlowgraphNodeTypeValue{lateNodeType{}}), nil)
}

// Close releases nothing.
func (lateController) Close() error { return nil }

// TestFlowgraphWatchFollowsNodeType loads and unloads the plugin that supplies
// a node's type, and expects the watch to clear and restore the node's draft
// without any change to the World.
func TestFlowgraphWatchFollowsNodeType(t *testing.T) {
	// Author a node of the type while nothing supplies it.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: "flowgraph/first", Name: "first"}, ""); err != nil {
		t.Fatal(err)
	}
	service := serveGraph(t, tb, "flowgraph/first")
	if _, err := service.UpdateFlowgraph(ctx, setNode("late", &flowgraph.FlowgraphNode{TypeId: lateNodeTypeID}, 0)); err != nil {
		t.Fatal(err)
	}
	stream, err := service.WatchFlowgraph(ctx, &flowgraph.WatchFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	requireDraft := func(want string) {
		t.Helper()
		msg, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if got := msg.GetSnapshot().GetDrafts()["late"]; got != want {
			t.Fatalf("draft = %q, want %q", got, want)
		}
	}
	const missing = `no plugin loaded here supplies node type "test/late"`
	requireDraft(missing)

	// Load the plugin twice, so a released registration is not remembered.
	for range 2 {
		release, err := tb.Bus.AddController(ctx, lateController{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		requireDraft("")
		release()
		requireDraft(missing)
	}
}

// _ is a type assertion.
var (
	_ controller.Controller       = lateController{}
	_ flowgraph.FlowgraphNodeType = lateNodeType{}
)
