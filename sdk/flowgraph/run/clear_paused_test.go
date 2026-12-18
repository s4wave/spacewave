package flowgraph_run_test

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// clearPaused applies ClearPausedBranches in one write transaction.
func (e *env) clearPaused(runKey string, opts flowgraph_run.ClearPausedOptions) (flowgraph_run.ClearPausedResult, error) {
	var res flowgraph_run.ClearPausedResult
	var err error
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		res, err = flowgraph_run.ClearPausedBranches(ctx, tx, runKey, opts)
		return nil
	})
	return res, err
}

// TestClearPausedBranchesSelective verifies filtering by node, key and gate
// pause, dropping arrivals only for cleared branches while preserving active
// activations, unpaused arrivals and event-source cursors.
func TestClearPausedBranchesSelective(t *testing.T) {
	// Build a standing run with a keyed Step ("ci"), an unbounded unkeyed Step
	// ("scan"), a bounded unkeyed Step ("bounded"), and a gated keyed Step ("exec").
	e := newEnv(t)
	ciStep := e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)
	ciStep.GetStep().Keyed = true
	scanStep := e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)
	boundedStep := e.step([]string{"in"}, [2]string{"done", "none"}, true, &s4wave_flowgraph.FlowgraphBound{MaxVisits: 4})
	execStep := e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)
	execStep.GetStep().Keyed = true
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID:  sourceNode(),
		"ci":      ciStep,
		"scan":    scanStep,
		"bounded": boundedStep,
		"exec":    execStep,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-ci":      connect(sourceID, "events", "ci", "in"),
		"src-scan":    connect(sourceID, "events", "scan", "in"),
		"src-bounded": connect(sourceID, "events", "bounded", "in"),
		"src-exec":    connect(sourceID, "events", "exec", "in"),
	})
	e.standingRun()

	// Seed failure-paused branches, a gate-paused branch, queued arrivals
	// (including an unpaused key and an unkeyed Step arrival carrying a key),
	// a running activation, visits and an event-source cursor.
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Cursor = map[string][]byte{sourceID: []byte("seq-7789")}
		run.Visits = map[string]*s4wave_flowgraph.FlowgraphVisits{
			"ci":      {Count: 10, Spend: 5},
			"scan":    {Count: 4, Spend: 1},
			"bounded": {Count: 4, Spend: 1},
			"exec":    {Count: 2, Spend: 3},
		}
		run.Activations = []*s4wave_flowgraph.FlowgraphActivation{
			{NodeId: "ci", Key: "live-repo", TaskKey: standingKey + "/job/task/live"},
		}
		run.PausedBranches = []*s4wave_flowgraph.FlowgraphPausedBranch{
			{NodeId: "ci", Key: "repo-a", Reason: "durability wait"},
			{NodeId: "ci", Key: "repo-b", Reason: "durability wait"},
			{NodeId: "scan", Key: "", Reason: "old scan failure"},
			{NodeId: "bounded", Key: "", Reason: "step reached its bound of 4 visits"},
			{NodeId: "exec", Key: "cand-1", Reason: "gate closed", GateObjectKey: "glados/fill/gates/ag"},
		}
		run.Arrivals = []*s4wave_flowgraph.FlowgraphArrival{
			{NodeId: "ci", Port: "in", Key: "repo-a"},
			{NodeId: "ci", Port: "in", Key: "repo-a"},
			{NodeId: "ci", Port: "in", Key: "repo-b"},
			{NodeId: "ci", Port: "in", Key: "unpaused-repo"},
			{NodeId: "scan", Port: "in", Key: "carried-key"},
			{NodeId: "exec", Port: "in", Key: "cand-1"},
		}
	})

	// Clear one keyed branch on "ci" with DropArrivals: only repo-a's pause and
	// its two arrivals are removed; visits on "ci" stay because repo-b remains paused.
	res, err := e.clearPaused(standingKey, flowgraph_run.ClearPausedOptions{
		NodeID:       "ci",
		Key:          "repo-a",
		DropArrivals: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ClearedBranches != 1 || res.DroppedArrivals != 2 {
		t.Fatalf("clear repo-a = %+v, want {1 2}", res)
	}
	got := e.readStanding()
	if got.GetVisits()["ci"].GetCount() != 10 {
		t.Fatalf("ci visits = %d, want 10 while repo-b stays paused", got.GetVisits()["ci"].GetCount())
	}
	if string(got.GetCursor()[sourceID]) != "seq-7789" {
		t.Fatalf("cursor changed to %q", got.GetCursor()[sourceID])
	}
	if len(got.GetActivations()) != 1 || got.GetActivations()[0].GetKey() != "live-repo" {
		t.Fatalf("activations changed: %+v", got.GetActivations())
	}

	// Clear all remaining failure-paused branches without touching gate-paused
	// "exec"; unkeyed "scan" drops its arrival even though it carried a key,
	// unbounded Steps keep Visits while bounded Steps reset Visits, and "ci"
	// keeps its unpaused-repo arrival.
	res, err = e.clearPaused(standingKey, flowgraph_run.ClearPausedOptions{
		DropArrivals: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ClearedBranches != 3 || res.DroppedArrivals != 2 {
		t.Fatalf("clear failure-paused = %+v, want {3 2}", res)
	}
	got = e.readStanding()
	if len(got.GetPausedBranches()) != 1 || got.GetPausedBranches()[0].GetNodeId() != "exec" {
		t.Fatalf("remaining paused branches = %+v, want only gate-paused exec", got.GetPausedBranches())
	}
	if len(got.GetArrivals()) != 2 {
		t.Fatalf("remaining arrivals = %+v, want unpaused-repo and gate-paused cand-1", got.GetArrivals())
	}
	if got.GetVisits()["ci"].GetCount() != 10 {
		t.Fatalf("unbounded ci visits = %d, want 10 preserved", got.GetVisits()["ci"].GetCount())
	}
	if got.GetVisits()["scan"].GetCount() != 4 {
		t.Fatalf("unbounded scan visits = %d, want 4 preserved", got.GetVisits()["scan"].GetCount())
	}
	if _, exists := got.GetVisits()["bounded"]; exists {
		t.Fatal("bounded visits were not reset after clearing its paused branch")
	}
	if got.GetVisits()["exec"].GetCount() != 2 {
		t.Fatalf("gate-paused exec visits = %d, want 2", got.GetVisits()["exec"].GetCount())
	}

	// Repeating the same call is an idempotent no-op that does not bump the run revision.
	_, revBefore, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, standingKey)
	if err != nil {
		t.Fatal(err)
	}
	res, err = e.clearPaused(standingKey, flowgraph_run.ClearPausedOptions{DropArrivals: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.ClearedBranches != 0 || res.DroppedArrivals != 0 {
		t.Fatalf("noop clear = %+v, want {0 0}", res)
	}
	_, revAfter, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, standingKey)
	if err != nil {
		t.Fatal(err)
	}
	if revAfter != revBefore {
		t.Fatalf("noop clear bumped revision %d -> %d", revBefore, revAfter)
	}

	// Clearing with IncludeGatePaused removes the gate-paused branch while
	// keeping its arrival when DropArrivals is false.
	res, err = e.clearPaused(standingKey, flowgraph_run.ClearPausedOptions{
		NodeID:            "exec",
		IncludeGatePaused: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ClearedBranches != 1 || res.DroppedArrivals != 0 {
		t.Fatalf("clear gate-paused = %+v, want {1 0}", res)
	}
	got = e.readStanding()
	if len(got.GetPausedBranches()) != 0 {
		t.Fatalf("paused branches = %+v, want empty", got.GetPausedBranches())
	}
	if len(got.GetArrivals()) != 2 {
		t.Fatalf("arrivals = %+v, want both kept when DropArrivals is false", got.GetArrivals())
	}
}

// TestClearPausedBranchesStateTransitions verifies that clearing paused
// branches on a PAUSED run updates PausedNode/PauseReason and transitions the
// run back to RUNNING once empty, and refuses settled runs.
func TestClearPausedBranchesStateTransitions(t *testing.T) {
	// Create a non-standing run placed in PAUSED with two paused branches.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"a": e.step(nil, [2]string{"done", "none"}, true, nil),
		"b": e.step(nil, [2]string{"done", "none"}, true, nil),
	}, nil)
	const runKey = graphKey + "/run-clear"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.StartRun(ctx, tx, e.sender, runKey, graphKey, clusterKey, nil)
	})
	e.writeRun(runKey, func(run *s4wave_flowgraph.FlowgraphRun) {
		run.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
		run.PausedNode = "a"
		run.PauseReason = "first failure"
		run.PausedBranches = []*s4wave_flowgraph.FlowgraphPausedBranch{
			{NodeId: "a", Reason: "first failure"},
			{NodeId: "b", Reason: "second failure"},
		}
	})

	// Clearing "a" leaves the run PAUSED with PausedNode/PauseReason pointing at "b".
	res, err := e.clearPaused(runKey, flowgraph_run.ClearPausedOptions{NodeID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ClearedBranches != 1 {
		t.Fatalf("clear a = %+v, want 1", res)
	}
	run, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, runKey)
	if err != nil {
		t.Fatal(err)
	}
	if run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED ||
		run.GetPausedNode() != "b" || run.GetPauseReason() != "second failure" {
		t.Fatalf("after clearing a: state=%s node=%q reason=%q", run.GetState(), run.GetPausedNode(), run.GetPauseReason())
	}

	// Clearing "b" resumes the run to RUNNING and clears PausedNode and PauseReason.
	res, err = e.clearPaused(runKey, flowgraph_run.ClearPausedOptions{NodeID: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ClearedBranches != 1 {
		t.Fatalf("clear b = %+v, want 1", res)
	}
	run, _, err = s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, runKey)
	if err != nil {
		t.Fatal(err)
	}
	if run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING ||
		run.GetPausedNode() != "" || run.GetPauseReason() != "" {
		t.Fatalf("after clearing b: state=%s node=%q reason=%q", run.GetState(), run.GetPausedNode(), run.GetPauseReason())
	}

	// Cancelling the run makes further ClearPausedBranches calls fail.
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.CancelRun(ctx, tx, runKey)
	})
	if _, err := e.clearPaused(runKey, flowgraph_run.ClearPausedOptions{}); err == nil {
		t.Fatal("ClearPausedBranches succeeded on a CANCELLED run")
	}
}
