package flowgraph_run_test

import (
	"context"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// readRunAt reads the run at key.
func (e *env) readRunAt(key string) *s4wave_flowgraph.FlowgraphRun {
	// Find the run object.
	obj, found, err := e.tb.WorldState.GetObject(e.ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		e.t.Fatalf("run %s: %v, %v", key, found, err)
	}

	// Unmarshal the run from the object's block.
	var run *s4wave_flowgraph.FlowgraphRun
	_, _, err = world.AccessObjectState(e.ctx, obj, false, func(cursor *block.Cursor) error {
		var err error
		run, err = s4wave_flowgraph.UnmarshalFlowgraphRun(e.ctx, cursor)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return run
}

// branchNodes lists the node IDs of the run's paused branches.
func branchNodes(run *s4wave_flowgraph.FlowgraphRun) []string {
	var ids []string
	for _, branch := range run.GetPausedBranches() {
		ids = append(ids, branch.GetNodeId())
	}
	return ids
}

// TestRepinStandingRunDropsStaleBranches parks branches on a surviving Step and
// edits the Step's gate or keying, and checks that the repin drops each branch
// the new graph no longer matches, so the next advance evaluates the new gate,
// and that a PAUSED run left with no branch resumes instead of sticking.
func TestRepinStandingRunDropsStaleBranches(t *testing.T) {
	const oldGate, newGate = "gate/old", "gate/new"
	gated := func(e *env, gate string, keyed bool) *s4wave_flowgraph.FlowgraphNode {
		// Build a Step bound to the gate.
		node := e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)
		node.GetStep().GateObjectKey = gate
		node.GetStep().Keyed = keyed
		return node
	}
	for _, tc := range []struct {
		name string
		// initialKeyed sets whether Step a starts keyed.
		initialKeyed bool
		// edit is the node edit applied to Step a.
		edit func(e *env) *s4wave_flowgraph.FlowgraphNode
		// branch is the branch a holds when the graph is edited.
		branch *s4wave_flowgraph.FlowgraphPausedBranch
		// other keeps a second, unrelated branch on b.
		other      bool
		wantBranch []string
		wantState  s4wave_flowgraph.FlowgraphRunState
		wantPaused string
	}{
		{
			name:       "gate rebound",
			edit:       func(e *env) *s4wave_flowgraph.FlowgraphNode { return gated(e, newGate, false) },
			branch:     &s4wave_flowgraph.FlowgraphPausedBranch{NodeId: "a", GateObjectKey: oldGate, Reason: "gate closed"},
			wantState:  s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING,
			wantPaused: "",
		},
		{
			name:       "gate removed",
			edit:       func(e *env) *s4wave_flowgraph.FlowgraphNode { return gated(e, "", false) },
			branch:     &s4wave_flowgraph.FlowgraphPausedBranch{NodeId: "a", GateObjectKey: oldGate, Reason: "gate closed"},
			wantState:  s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING,
			wantPaused: "",
		},
		{
			name:       "other branch keeps the run paused",
			edit:       func(e *env) *s4wave_flowgraph.FlowgraphNode { return gated(e, newGate, false) },
			branch:     &s4wave_flowgraph.FlowgraphPausedBranch{NodeId: "a", GateObjectKey: oldGate, Reason: "gate closed"},
			other:      true,
			wantBranch: []string{"b"},
			wantState:  s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED,
			wantPaused: "b",
		},
		{
			name: "same gate keeps its branch",
			edit: func(e *env) *s4wave_flowgraph.FlowgraphNode {
				n := gated(e, " "+oldGate+" ", false)
				n.Parameters = map[string]string{"x": "y"}
				return n
			},
			branch:     &s4wave_flowgraph.FlowgraphPausedBranch{NodeId: "a", GateObjectKey: oldGate, Reason: "gate closed"},
			wantBranch: []string{"a"},
			wantState:  s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED,
			wantPaused: "a",
		},
		{
			name:         "keyed branch of a Step no longer keyed",
			initialKeyed: true,
			edit:         func(e *env) *s4wave_flowgraph.FlowgraphNode { return gated(e, oldGate, false) },
			branch:       &s4wave_flowgraph.FlowgraphPausedBranch{NodeId: "a", Key: "k1", GateObjectKey: oldGate, Reason: "gate closed"},
			wantState:    s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING,
			wantPaused:   "",
		},
		{
			name:         "keyed Step keeps empty-key branch across unrelated edit",
			initialKeyed: true,
			edit: func(e *env) *s4wave_flowgraph.FlowgraphNode {
				n := gated(e, oldGate, true)
				n.Parameters = map[string]string{"x": "y"}
				return n
			},
			branch:     &s4wave_flowgraph.FlowgraphPausedBranch{NodeId: "a", Key: "", GateObjectKey: oldGate, Reason: "gate closed"},
			wantBranch: []string{"a"},
			wantState:  s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED,
			wantPaused: "a",
		},
		{
			name:         "unkeyed Step becoming keyed drops stale branch",
			initialKeyed: false,
			edit:         func(e *env) *s4wave_flowgraph.FlowgraphNode { return gated(e, oldGate, true) },
			branch:       &s4wave_flowgraph.FlowgraphPausedBranch{NodeId: "a", Key: "", GateObjectKey: oldGate, Reason: "gate closed"},
			wantState:    s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING,
			wantPaused:   "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Run a graph of a source feeding the gated Step a and Step b, and
			// pause the standing run on the branches.
			e := newEnv(t)
			e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
				sourceID: sourceNode(),
				"a":      gated(e, oldGate, tc.initialKeyed),
				"b":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
			}, map[string]*s4wave_flowgraph.FlowgraphConnection{
				"src-a": connect(sourceID, "events", "a", "in"),
				"src-b": connect(sourceID, "events", "b", "in"),
			})
			e.standingRun()
			e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
				// Pause the run on the test's branches.
				run.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
				run.PausedNode, run.PauseReason = "a", "gate closed"
				run.PausedBranches = []*s4wave_flowgraph.FlowgraphPausedBranch{tc.branch.CloneVT()}
				if tc.other {
					run.PausedBranches = append(run.PausedBranches, &s4wave_flowgraph.FlowgraphPausedBranch{NodeId: "b", Reason: "step is missing inputs"})
				}
			})

			// Edit Step a and repin.
			e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"a": tc.edit(e)}})
			if wrote, err := e.repin(); err != nil || !wrote {
				t.Fatalf("repin = %v, %v; want a write", wrote, err)
			}

			// The stale branch is gone and the run's pause follows what remains.
			run := e.readStanding()
			if got := branchNodes(run); !slices.Equal(got, tc.wantBranch) {
				t.Fatalf("paused branches = %v, want %v", got, tc.wantBranch)
			}
			if run.GetState() != tc.wantState || run.GetPausedNode() != tc.wantPaused {
				t.Fatalf("run = %s paused at %q, want %s at %q", run.GetState(), run.GetPausedNode(), tc.wantState, tc.wantPaused)
			}
			if tc.wantPaused == "" && run.GetPauseReason() != "" {
				t.Fatalf("pause reason = %q, want none", run.GetPauseReason())
			}
		})
	}
}

// TestRepinStandingRunSettledChild removes composite Steps whose child runs
// already settled, and checks that the repin neither fails nor changes the
// settled runs.
func TestRepinStandingRunSettledChild(t *testing.T) {
	// Run a source feeding Steps a, b and c, and settle one child run as
	// complete and one as cancelled.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
		"b":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
		"c":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a": connect(sourceID, "events", "a", "in"),
		"src-b": connect(sourceID, "events", "b", "in"),
		"src-c": connect(sourceID, "events", "c", "in"),
	})
	e.standingRun()
	children := map[string]s4wave_flowgraph.FlowgraphRunState{
		"runs/child-complete":  s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE,
		"runs/child-cancelled": s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED,
	}
	for key, state := range children {
		// Start the child run, then settle it.
		e.exec(func(ctx context.Context, tx world.WorldState) error {
			return flowgraph_run.StartRun(ctx, tx, e.sender, key, graphKey, clusterKey, nil)
		})
		e.writeRun(key, func(run *s4wave_flowgraph.FlowgraphRun) { run.State = state })
	}
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Activations = []*s4wave_flowgraph.FlowgraphActivation{
			{NodeId: "b", ChildRunKey: "runs/child-complete"},
			{NodeId: "c", ChildRunKey: "runs/child-cancelled"},
		}
	})

	// Remove both composite Steps and repin.
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		RemoveNodeIds:       []string{"b", "c"},
		RemoveConnectionIds: []string{"src-b", "src-c"},
	})
	if wrote, err := e.repin(); err != nil || !wrote {
		t.Fatalf("repin = %v, %v; want a write", wrote, err)
	}

	// Both activations ended and each child run kept its settled state.
	for _, activation := range e.readStanding().GetActivations() {
		if !activation.GetDone() {
			t.Fatalf("activation of %s is still unfinished", activation.GetNodeId())
		}
	}
	for key, state := range children {
		if got := e.readRunAt(key).GetState(); got != state {
			t.Fatalf("child %s = %s, want %s", key, got, state)
		}
	}
}

// TestRepinStandingRunStepBecomesSource changes a Step's node into an event
// source under a standing run with an unfinished activation, and checks that
// the repin ends the activation and drops the Step-owned state, and that the
// run keeps routing the Steps that stay.
func TestRepinStandingRunStepBecomesSource(t *testing.T) {
	// Run a source feeding Steps a and c with no worker, so an event leaves an
	// unfinished activation of each, and give c a visit count and a cursor.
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
	e.startControllerOn(e.tb.EngineID, key)
	e.deliverStanding("", "c1", event("e1", ""))
	e.waitFor("two activations", func() bool { return len(e.readStanding().GetActivations()) == 2 })
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Cursor["c"] = []byte("c9")
		run.Visits["c"] = &s4wave_flowgraph.FlowgraphVisits{Count: 4}
	})

	// Change c from a Step into an event source and repin.
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:            map[string]*s4wave_flowgraph.FlowgraphNode{"c": sourceNode()},
		RemoveConnectionIds: []string{"src-c"},
	})
	if wrote, err := e.repin(); err != nil || !wrote {
		t.Fatalf("repin = %v, %v; want a write", wrote, err)
	}

	// The Step-owned state of c is gone, including the event-source cursor of
	// the node that changed type.
	run := e.readStanding()
	for _, activation := range run.GetActivations() {
		if activation.GetNodeId() == "c" && !activation.GetDone() {
			t.Fatal("c's activation is still unfinished")
		}
	}
	if run.GetVisits()["c"] != nil || run.GetCursor()["c"] != nil {
		t.Fatalf("c keeps visits %v and cursor %q", run.GetVisits()["c"], run.GetCursor()["c"])
	}

	// Start the worker: a finishes after the repin and the run keeps running.
	e.startWorker()
	e.waitFor("a runs", func() bool { return e.readStanding().GetVisits()["a"].GetCount() == 1 })
	run = e.readStanding()
	if run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING || run.GetVisits()["c"] != nil {
		t.Fatalf("run = %s with c visits %v, want running with none", run.GetState(), run.GetVisits()["c"])
	}
}

// TestRepinStandingRunDropsStaleInbox repins a standing run whose surviving
// Step holds live inputs for a port the new graph removes, and checks that the
// repin drops only that input.
func TestRepinStandingRunDropsStaleInbox(t *testing.T) {
	// Run a source feeding a on ports in and old, with a live input for each.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in", "old"}, [2]string{"done", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-in":  connect(sourceID, "events", "a", "in"),
		"src-old": connect(sourceID, "events", "a", "old"),
	})
	e.standingRun()
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Activations = []*s4wave_flowgraph.FlowgraphActivation{{
			NodeId:  "a",
			TaskKey: "tasks/a",
			Inbox: []*s4wave_flowgraph.FlowgraphLiveInput{
				{Seq: 1, Arrival: &s4wave_flowgraph.FlowgraphArrival{NodeId: "a", Port: "in"}},
				{Seq: 2, Arrival: &s4wave_flowgraph.FlowgraphArrival{NodeId: "a", Port: "old"}},
			},
		}}
	})

	// Remove the old port and repin.
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:            map[string]*s4wave_flowgraph.FlowgraphNode{"a": e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)},
		RemoveConnectionIds: []string{"src-old"},
	})
	if wrote, err := e.repin(); err != nil || !wrote {
		t.Fatalf("repin = %v, %v; want a write", wrote, err)
	}

	// Only the live input for the surviving port stays.
	activations := e.readStanding().GetActivations()
	if len(activations) != 1 || activations[0].GetDone() || len(activations[0].GetInbox()) != 1 || activations[0].GetInbox()[0].GetSeq() != 1 {
		t.Fatalf("activations = %v, want a's unfinished with only the in input", activations)
	}
}

// TestRepinStandingRunRestartsEventSource edits the parameters of a running
// event-source node, and checks that the repin restarts its stream with them.
func TestRepinStandingRunRestartsEventSource(t *testing.T) {
	// Run the standing run and wait for the source's stream to open.
	e := newEnv(t)
	src, key := e.counterGraph()
	e.startControllerOn(e.tb.EngineID, key)
	e.waitWatching(src, 1)
	if params, err := src.waitOpened(e.ctx, 1); err != nil || len(params) != 0 {
		t.Fatalf("first stream parameters = %v, %v; want none", params, err)
	}

	// Change only the source node's parameters and repin.
	source := &s4wave_flowgraph.FlowgraphNode{
		TypeId:     s4wave_flowgraph.EventSourceNodeTypeID,
		ObjectKey:  counterKey,
		Ports:      []*s4wave_flowgraph.FlowgraphPort{port("event", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)},
		Parameters: map[string]string{"interval": "5s"},
	}
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{sourceID: source}})
	if wrote, err := e.repin(); err != nil || !wrote {
		t.Fatalf("repin = %v, %v; want a write", wrote, err)
	}

	// The stream opens again with the edited parameters.
	params, err := src.waitOpened(e.ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if params["interval"] != "5s" {
		t.Fatalf("restarted stream parameters = %v, want interval=5s", params)
	}
	e.waitWatching(src, 1)
}
