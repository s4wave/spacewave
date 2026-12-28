package flowgraph_run_test

import (
	"context"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// sourceNode returns an event-source node with one output port.
func sourceNode() *s4wave_flowgraph.FlowgraphNode {
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId: "test/event-source",
		Ports:  []*s4wave_flowgraph.FlowgraphPort{port("events", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)},
	}
}

// createEventObject creates the object the standing run's events reference.
func (e *env) createEventObject() {
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, tx, eventObjectKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_flowgraph.FlowgraphVisits{}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		return err
	})
}

// repin repins the standing run and returns whether it wrote.
func (e *env) repin() (bool, error) {
	// Repin in a write transaction and keep the result of the call.
	var wrote bool
	var err error
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		wrote, err = flowgraph_run.RepinStandingRun(ctx, tx, graphKey)
		return nil
	})
	return wrote, err
}

// writeStanding rewrites the standing run with change applied.
func (e *env) writeStanding(change func(run *s4wave_flowgraph.FlowgraphRun)) {
	e.writeRun(standingKey, change)
}

// writeRun rewrites the run at key with change applied.
func (e *env) writeRun(key string, change func(run *s4wave_flowgraph.FlowgraphRun)) {
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		obj, found, err := tx.GetObject(ctx, key)
		defer world.ReleaseObjectState(obj)
		if err != nil || !found {
			return errors.Wrap(err, "run "+key)
		}
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			run, err := s4wave_flowgraph.UnmarshalFlowgraphRun(ctx, cursor)
			if err != nil {
				return err
			}
			change(run)
			cursor.SetBlock(run, true)
			return nil
		})
		return err
	})
}

// pinnedNodes lists the node IDs of the standing run's pinned graph.
func (e *env) pinnedNodes() map[string]bool {
	// Follow the run's graph reference in a read.
	ids := make(map[string]bool)
	obj, found, err := e.tb.WorldState.GetObject(e.ctx, standingKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		e.t.Fatalf("standing run: %v, %v", found, err)
	}

	// List the graph's nodes.
	_, _, err = world.AccessObjectState(e.ctx, obj, false, func(cursor *block.Cursor) error {
		run, err := s4wave_flowgraph.UnmarshalFlowgraphRun(e.ctx, cursor)
		if err != nil {
			return err
		}
		graph, err := run.FollowGraph(e.ctx, cursor)
		for id := range graph.GetNodes() {
			ids[id] = true
		}
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return ids
}

// TestRepinStandingRunNoop checks that a run on the current graph is left as
// it is, and that a Flowgraph without a standing run, or whose standing key
// holds another run, is refused.
func TestRepinStandingRunNoop(t *testing.T) {
	// Refuse a Flowgraph that has no standing run.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{"src-a": connect(sourceID, "events", "a", "in")})
	if _, err := e.repin(); !errors.Is(err, world.ErrObjectNotFound) {
		t.Fatalf("repin without a standing run: %v, want not found", err)
	}

	// A repin of a run on the current graph writes nothing.
	e.standingRun()
	created := e.readStanding()
	for range 2 {
		wrote, err := e.repin()
		if err != nil || wrote {
			t.Fatalf("repin on the current graph = %v, %v; want no write", wrote, err)
		}
	}
	if !e.readStanding().EqualVT(created) {
		t.Fatal("a no-op repin changed the run")
	}
}

// TestRepinStandingRunRefusesOtherRun checks that an object under the standing
// run's key that is not a standing run is refused.
func TestRepinStandingRunRefusesOtherRun(t *testing.T) {
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"a": e.step(nil, [2]string{"done", "none"}, true, nil),
	}, nil)
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.StartRun(ctx, tx, e.sender, standingKey, graphKey, clusterKey, nil)
	})
	if _, err := e.repin(); err == nil {
		t.Fatal("repinned a run that is not standing")
	}
}

// TestRepinStandingRunDropsRemoved edits the graph under a standing run that
// holds state for every node, and checks that the repin pins the new graph,
// keeps what the surviving nodes hold, and drops the rest.
func TestRepinStandingRunDropsRemoved(t *testing.T) {
	// Run a graph of two sources and two Steps, and give the run a cursor for
	// each source, an arrival for each Step and visits for both.
	e := newEnv(t)
	const source2 = "src2"
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		source2:  sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
		"b":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a":  connect(sourceID, "events", "a", "in"),
		"src2-b": connect(source2, "events", "b", "in"),
	})
	e.standingRun()
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Cursor = map[string][]byte{sourceID: []byte("c1"), source2: []byte("c2")}
		run.Arrivals = []*s4wave_flowgraph.FlowgraphArrival{{NodeId: "a", Port: "in"}, {NodeId: "b", Port: "in"}}
		run.Visits = map[string]*s4wave_flowgraph.FlowgraphVisits{"a": {Count: 2}, "b": {Count: 3}}
	})
	before := e.readStanding()

	// Remove the second source and Step, and edit the first Step.
	step := e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)
	step.Parameters = map[string]string{"edited": "yes"}
	revision := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:            map[string]*s4wave_flowgraph.FlowgraphNode{"a": step},
		RemoveNodeIds:       []string{source2, "b"},
		RemoveConnectionIds: []string{"src2-b"},
	})
	wrote, err := e.repin()
	if err != nil || !wrote {
		t.Fatalf("repin = %v, %v; want a write", wrote, err)
	}

	// The run pins the new revision and graph, keeps the surviving source's
	// cursor, arrival and visits, and drops the removed ones.
	run := e.readStanding()
	if run.GetFlowgraphRevision() != revision || run.GetFlowgraphRevision() == before.GetFlowgraphRevision() {
		t.Fatalf("pinned revision = %d, want %d", run.GetFlowgraphRevision(), revision)
	}
	if nodes := e.pinnedNodes(); len(nodes) != 2 || !nodes["a"] || !nodes[sourceID] {
		t.Fatalf("pinned nodes = %v, want the source and a", nodes)
	}
	if len(run.GetCursor()) != 1 || string(run.GetCursor()[sourceID]) != "c1" {
		t.Fatalf("cursor = %v, want only the surviving source's", run.GetCursor())
	}
	if len(run.GetArrivals()) != 1 || run.GetArrivals()[0].GetNodeId() != "a" {
		t.Fatalf("arrivals = %v, want only a's", run.GetArrivals())
	}
	if len(run.GetVisits()) != 1 || run.GetVisits()["a"].GetCount() != 2 {
		t.Fatalf("visits = %v, want only a's", run.GetVisits())
	}

	// A second repin finds the run current.
	if wrote, err := e.repin(); err != nil || wrote {
		t.Fatalf("second repin = %v, %v; want no write", wrote, err)
	}
}

// TestRepinStandingRunRunsNewGraph repins a running standing run onto a graph
// with a new Step and checks that the next event crosses it.
func TestRepinStandingRunRunsNewGraph(t *testing.T) {
	// Run the graph of a source feeding a, and cross one event.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{"src-a": connect(sourceID, "events", "a", "in")})
	e.createEventObject()
	key := e.standingRun()
	e.startWorker()
	_, ref, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	e.deliverStanding("", "c1", event("e1", ""))

	// Let the first event settle. A visit counts when its Step starts, so an
	// edit made while a still runs would send the first event to b as well.
	e.waitVisits(1)

	// Add b after a and repin the running run.
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:       map[string]*s4wave_flowgraph.FlowgraphNode{"b": e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)},
		SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{"a-b": connect("a", "done", "b", "in")},
	})
	if wrote, err := e.repin(); err != nil || !wrote {
		t.Fatalf("repin = %v, %v; want a write", wrote, err)
	}

	// The next event crosses both Steps, and the cursor carried over.
	e.deliverStanding("c1", "c2", event("e2", ""))
	run := e.waitVisits(2)
	if count := run.GetVisits()["b"].GetCount(); count != 1 {
		t.Fatalf("b visits = %d, want only the event after the edit", count)
	}
}

// TestResumeStandingRunAppliesEdit checks that Resume, the control the CLI and
// the editor offer, moves a running standing run onto an edited graph, so the
// next event reaches a Step the edit added and earlier events stay delivered.
func TestResumeStandingRunAppliesEdit(t *testing.T) {
	// Start the standing run of a graph whose source feeds a, and cross one event.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{"src-a": connect(sourceID, "events", "a", "in")})
	e.createEventObject()
	key := e.standingRun()
	e.startWorker()
	_, ref, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	e.deliverStanding("", "c1", event("e1", ""))

	// Let the first event settle, so only the next one can reach b.
	e.waitVisits(1)

	// Add b after a and resume the run, which is not paused.
	edited := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:       map[string]*s4wave_flowgraph.FlowgraphNode{"b": e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)},
		SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{"a-b": connect("a", "done", "b", "in")},
	})
	e.exec(func(ctx context.Context, tx world.WorldState) error { return flowgraph_run.ResumeRun(ctx, tx, key) })
	run := e.readStanding()
	if run.GetFlowgraphRevision() != edited || string(run.GetCursor()[sourceID]) != "c1" {
		t.Fatalf("resumed run at rev %d with cursor %q, want rev %d and c1", run.GetFlowgraphRevision(), run.GetCursor()[sourceID], edited)
	}

	// The next event crosses both Steps.
	e.deliverStanding("c1", "c2", event("e2", ""))
	run = e.waitVisits(2)
	if count := run.GetVisits()["b"].GetCount(); count != 1 {
		t.Fatalf("b visits = %d, want only the event after the edit", count)
	}
}

// TestRepinStandingRunInFlightActivations repins while the run holds
// unfinished activations, one of a Step the new graph removes and one of a
// Step that stays, and checks that the removed one never routes, the kept one
// completes into the new graph, and the run never pauses.
func TestRepinStandingRunInFlightActivations(t *testing.T) {
	// Run a source feeding a and c with no worker, so an event leaves an
	// unfinished activation of each.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
		"c":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a": connect(sourceID, "events", "a", "in"),
		"src-c": connect(sourceID, "events", "c", "in"),
	})
	e.createEventObject()
	key := e.standingRun()
	_, ref, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	e.deliverStanding("", "c1", event("e1", ""))
	e.waitFor("two activations", func() bool { return len(e.readStanding().GetActivations()) == 2 })

	// Remove c and add b after a, then repin.
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:            map[string]*s4wave_flowgraph.FlowgraphNode{"b": e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)},
		SetConnections:      map[string]*s4wave_flowgraph.FlowgraphConnection{"a-b": connect("a", "done", "b", "in")},
		RemoveNodeIds:       []string{"c"},
		RemoveConnectionIds: []string{"src-c"},
	})
	if wrote, err := e.repin(); err != nil || !wrote {
		t.Fatalf("repin = %v, %v; want a write", wrote, err)
	}
	for _, activation := range e.readStanding().GetActivations() {
		if activation.GetNodeId() == "c" && !activation.GetDone() {
			t.Fatal("the removed Step's activation is still unfinished")
		}
	}

	// Start the worker: a finishes after the repin and routes into b.
	e.startWorker()
	e.waitFor("b runs", func() bool { return e.readStanding().GetVisits()["b"].GetCount() == 1 })
	run := e.readStanding()
	if run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING || run.GetPausedNode() != "" || len(run.GetPausedBranches()) != 0 {
		t.Fatalf("run = %s paused at %q, want running", run.GetState(), run.GetPausedNode())
	}
}
