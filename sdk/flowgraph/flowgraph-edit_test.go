//go:build !js

package s4wave_flowgraph_test

import (
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_alarm "github.com/s4wave/spacewave/sdk/alarm"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// setNode returns an edit that replaces one node.
func setNode(id string, node *flowgraph.FlowgraphNode, expected uint64) *flowgraph.UpdateFlowgraphRequest {
	return &flowgraph.UpdateFlowgraphRequest{
		SetNodes:         map[string]*flowgraph.FlowgraphNode{id: node},
		ExpectedRevision: expected,
	}
}

// storeGraph writes a graph body directly, as an older build or a peer could.
func storeGraph(t *testing.T, engine *sdk_engine.SDKEngine, key string, graph *flowgraph.Flowgraph) {
	// Replace the body in one transaction.
	t.Helper()
	tx, err := engine.NewTransaction(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	obj, err := world.MustGetObject(t.Context(), tx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := world.AccessObjectState(t.Context(), obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(graph, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// TestFlowgraphRefusesUnknownNodeType refuses a type nothing can supply, and
// keeps a graph that already holds one, or a plugin type, open and editable.
func TestFlowgraphRefusesUnknownNodeType(t *testing.T) {
	// Refuse a bare type that is not built in, and name it.
	client, engine, invoker := setupFlowgraphClient(t)
	service := mountFlowgraph(t, client, invoker, "flowgraph/first")
	_, err := service.UpdateFlowgraph(t.Context(), setNode("bad", &flowgraph.FlowgraphNode{TypeId: "no-such-type"}, 0))
	if err == nil || !strings.Contains(err.Error(), `node "bad": unknown node type "no-such-type"`) {
		t.Fatalf("unknown node type: %v", err)
	}
	read, err := service.GetFlowgraph(t.Context(), &flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(read.GetSnapshot().GetState().GetNodes()) != 0 {
		t.Fatal("the refused node was stored")
	}

	// Accept every built-in type.
	for _, typeID := range flowgraph.CoreNodeTypeIDs() {
		if typeID == flowgraph.StepNodeTypeID {
			continue
		}
		node := &flowgraph.FlowgraphNode{TypeId: typeID}
		if typeID == flowgraph.ObjectSinkNodeTypeID {
			node.ObjectKey = "sink/state"
			node.Parameters = map[string]string{flowgraph.ObjectSinkTypeParameter: "test/state"}
		}
		if _, err := service.UpdateFlowgraph(t.Context(), setNode("core", node, 0)); err != nil {
			t.Fatalf("built-in node type %q: %v", typeID, err)
		}
	}

	// Store a plugin type and a type no edit could add any more.
	storeGraph(t, engine, "flowgraph/first", &flowgraph.Flowgraph{Name: "stored", Nodes: map[string]*flowgraph.FlowgraphNode{
		"old":    {TypeId: "no-such-type", Parameters: map[string]string{"kept": "yes"}},
		"plugin": {TypeId: "test/unloaded", Parameters: map[string]string{"kept": "yes"}},
		"tcp":    graphNodes().GetSetNodes()["tcp"],
	}})

	// The graph opens with its settings, and only those two are drafts.
	read, err = service.GetFlowgraph(t.Context(), &flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	drafts := read.GetSnapshot().GetDrafts()
	if len(drafts) != 2 || !strings.Contains(drafts["old"], `"no-such-type"`) || drafts["plugin"] != `no plugin loaded here supplies node type "test/unloaded"` {
		t.Fatalf("drafts = %v", drafts)
	}
	if read.GetSnapshot().GetState().GetNodes()["plugin"].GetParameters()["kept"] != "yes" {
		t.Fatal("the unloaded plugin's node lost its settings")
	}

	// An edit may still change either draft's settings.
	for id, typeID := range map[string]string{"old": "no-such-type", "plugin": "test/unloaded"} {
		if _, err := service.UpdateFlowgraph(t.Context(), setNode(id, &flowgraph.FlowgraphNode{TypeId: typeID}, 0)); err != nil {
			t.Fatalf("edit draft %q: %v", id, err)
		}
	}
}

// TestFlowgraphRefusedConnectionNamesPorts checks that a refused connection
// names both ports, their directions and their types.
func TestFlowgraphRefusedConnectionNamesPorts(t *testing.T) {
	// Author the Device nodes and the Step.
	client, _, invoker := setupFlowgraphClient(t)
	service := mountFlowgraph(t, client, invoker, "flowgraph/first")
	if _, err := service.UpdateFlowgraph(t.Context(), graphNodes()); err != nil {
		t.Fatal(err)
	}

	// Refuse each kind of bad connection with both ends named.
	for name, tc := range map[string]struct {
		// connection is the refused connection.
		connection *flowgraph.FlowgraphConnection
		// want is the reason with both ends.
		want string
	}{
		"types differ": {
			&flowgraph.FlowgraphConnection{OutputNode: "tcp", OutputPort: "stream", InputNode: "step", InputPort: "in"},
			`connection "bad" cannot join output tcp.stream of type "stream" to input step.in of type "activation": the port types differ`,
		},
		"reversed": {
			&flowgraph.FlowgraphConnection{OutputNode: "local", OutputPort: "stream", InputNode: "tcp", InputPort: "stream"},
			`connection "bad" cannot join input local.stream of type "stream" to output tcp.stream of type "stream": a connection starts at an output port`,
		},
		"missing port": {
			&flowgraph.FlowgraphConnection{OutputNode: "tcp", OutputPort: "stream", InputNode: "local", InputPort: "nope"},
			`connection "bad" cannot join output tcp.stream of type "stream" to local.nope (no such port): both ports must exist`,
		},
		"missing node": {
			&flowgraph.FlowgraphConnection{OutputNode: "gone", OutputPort: "out", InputNode: "local", InputPort: "stream"},
			`connection "bad" cannot join gone.out (no such node) to input local.stream of type "stream": both ports must exist`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := service.UpdateFlowgraph(t.Context(), &flowgraph.UpdateFlowgraphRequest{
				SetConnections: map[string]*flowgraph.FlowgraphConnection{"bad": tc.connection},
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

// TestFlowgraphExpectedRevision edits one node from two clients that both read
// revision N. The second edit is refused, writes nothing and returns the first
// client's node. Edits of different nodes without the field both survive.
func TestFlowgraphExpectedRevision(t *testing.T) {
	// Mount the graph twice and read it once from each client.
	client, _, invoker := setupFlowgraphClient(t)
	first := mountFlowgraph(t, client, invoker, "flowgraph/first")
	second := mountFlowgraph(t, client, invoker, "flowgraph/first")
	if _, err := first.UpdateFlowgraph(t.Context(), graphNodes()); err != nil {
		t.Fatal(err)
	}
	read, err := second.GetFlowgraph(t.Context(), &flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	revision := read.GetSnapshot().GetRevision()
	address := func(value string) *flowgraph.FlowgraphNode {
		node := graphNodes().GetSetNodes()["tcp"]
		node.Parameters["address"] = value
		return node
	}

	// The first edit from revision N commits the next revision.
	won, err := first.UpdateFlowgraph(t.Context(), setNode("tcp", address("127.0.0.1:1"), revision))
	if err != nil {
		t.Fatal(err)
	}
	if won.GetStale() || won.GetSnapshot().GetRevision() <= revision {
		t.Fatalf("first edit: stale %v at revision %d", won.GetStale(), won.GetSnapshot().GetRevision())
	}

	// The second is refused and shown the graph the first one committed.
	lost, err := second.UpdateFlowgraph(t.Context(), setNode("tcp", address("127.0.0.1:2"), revision))
	if err != nil {
		t.Fatal(err)
	}
	if !lost.GetStale() || !lost.GetSnapshot().EqualVT(won.GetSnapshot()) {
		t.Fatalf("second edit: stale %v, snapshot %v", lost.GetStale(), lost.GetSnapshot())
	}
	read, err = second.GetFlowgraph(t.Context(), &flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !read.GetSnapshot().EqualVT(won.GetSnapshot()) {
		t.Fatal("the refused edit changed the graph")
	}

	// Redoing the edit from the revision it was shown commits.
	redone, err := second.UpdateFlowgraph(t.Context(), setNode("tcp", address("127.0.0.1:2"), lost.GetSnapshot().GetRevision()))
	if err != nil {
		t.Fatal(err)
	}
	if redone.GetStale() || redone.GetSnapshot().GetState().GetNodes()["tcp"].GetParameters()["address"] != "127.0.0.1:2" {
		t.Fatalf("redone edit = %v", redone)
	}

	// Two edits of different nodes without the field both survive.
	local := graphNodes().GetSetNodes()["local"]
	local.Parameters["address"] = "127.0.0.1:3"
	if _, err := first.UpdateFlowgraph(t.Context(), setNode("tcp", address("127.0.0.1:4"), 0)); err != nil {
		t.Fatal(err)
	}
	both, err := second.UpdateFlowgraph(t.Context(), setNode("local", local, 0))
	if err != nil {
		t.Fatal(err)
	}
	nodes := both.GetSnapshot().GetState().GetNodes()
	if both.GetStale() || nodes["tcp"].GetParameters()["address"] != "127.0.0.1:4" || nodes["local"].GetParameters()["address"] != "127.0.0.1:3" {
		t.Fatalf("unguarded edits left %v", nodes)
	}
}

// TestFlowgraphExplainsBinding binds an Alarm watch node to an Alarm, which is
// built in, and names the type of an object nothing registers. Both nodes keep
// their placement.
func TestFlowgraphExplainsBinding(t *testing.T) {
	// Create an Alarm, an object of a plugin's type and one without a type.
	client, engine, invoker := setupFlowgraphClient(t)
	tx, err := engine.NewTransaction(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for key, typeID := range map[string]string{"alarms/one": s4wave_alarm.AlarmTypeID, "thing/one": "test/unregistered", "thing/bare": ""} {
		obj, _, err := world.CreateWorldObject(t.Context(), tx, key, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_alarm.Alarm{}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		if typeID == "" {
			continue
		}
		if err := world_types.SetObjectType(t.Context(), tx, key, typeID); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Bind and place a watch on each.
	service := mountFlowgraph(t, client, invoker, "flowgraph/first")
	placement := &flowgraph.FlowgraphPlacements{Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/laptop"}}}
	updated, err := service.UpdateFlowgraph(t.Context(), &flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*flowgraph.FlowgraphNode{
			"alarm": {TypeId: "alarm/watch", ObjectKey: "alarms/one"},
			"other": {TypeId: "alarm/watch", ObjectKey: "thing/one"},
			"bare":  {TypeId: "alarm/watch", ObjectKey: "thing/bare"},
		},
		SetPlacements: map[string]*flowgraph.FlowgraphPlacements{"alarm": placement, "other": placement},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Require the Alarm bound, and the others to say what is missing.
	bindings := updated.GetSnapshot().GetBindings()
	requireBinding(t, bindings["alarm"], "alarms/one", s4wave_alarm.AlarmTypeID, flowgraph.FlowgraphBindingState_FLOWGRAPH_BINDING_STATE_BOUND)
	requireBinding(t, bindings["other"], "thing/one", "test/unregistered", flowgraph.FlowgraphBindingState_FLOWGRAPH_BINDING_STATE_UNREGISTERED)
	requireBinding(t, bindings["bare"], "thing/bare", "", flowgraph.FlowgraphBindingState_FLOWGRAPH_BINDING_STATE_UNREGISTERED)
	for id, want := range map[string]string{
		"alarm": "",
		"other": `no plugin loaded here registers object type "test/unregistered"`,
		"bare":  "the object has no type",
	} {
		if got := bindings[id].GetDetail(); got != want {
			t.Fatalf("%s detail = %q, want %q", id, got, want)
		}
	}
	if len(updated.GetSnapshot().GetPlacements()) != 2 || len(updated.GetSnapshot().GetDrafts()) != 0 {
		t.Fatalf("placements = %v, drafts = %v", updated.GetSnapshot().GetPlacements(), updated.GetSnapshot().GetDrafts())
	}
}
