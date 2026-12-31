package flowgraph_run

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// control starts the run's controller for the rest of the test.
func (e *finishEnv) control() {
	e.Helper()
	e.tb.StaticResolver.AddFactory(NewFactory(e.tb.Bus))
	_, ref, err := StartControllerWithConfig(e.ctx, e.tb.Bus, NewConfig(e.tb.EngineID, finishRunKey))
	if err != nil {
		e.Fatal(err)
	}
	e.Cleanup(ref.Release)
}

// waitRun waits until a run satisfies done, or fails the test after limit.
func (e *finishEnv) waitRun(what, runKey string, limit time.Duration, done func(*s4wave_flowgraph.FlowgraphRun) bool) {
	e.Helper()
	ctx, cancel := context.WithTimeout(e.ctx, limit)
	defer cancel()
	for {
		seqno, err := e.tb.WorldState.GetSeqno(ctx)
		if err != nil {
			e.Fatalf("waiting for %s: %v", what, err)
		}
		if done(e.readRun(runKey)) {
			return
		}
		if _, err := e.tb.WorldState.WaitSeqno(ctx, seqno+1); err != nil {
			e.Fatalf("waiting for %s: %v; run is %v", what, err, e.readRun(runKey))
		}
	}
}

// TestResumedChildWakesParent pauses a child run at a safe point and resumes it.
// Nothing but the child run object changes, and the parent's controller starts
// the child's next Step.
func TestResumedChildWakesParent(t *testing.T) {
	// Pause the child while its first Step runs.
	e := newFinishEnv(t)
	e.graph("flowgraph/leaf", finishNodes{"first": e.step(nil, []string{"out"}), "second": e.step([]string{"in"}, []string{"result"})},
		finishConnections{"second": finishConnect("first", "out", "second", "in")})
	e.start(finishNodes{"work": finishNode(&s4wave_flowgraph.FlowgraphStep{CompositeFlowgraphKey: "flowgraph/leaf"}, nil, []string{"result"})}, nil)
	child := e.readRun(finishRunKey).GetActivations()[0].GetChildRunKey()
	e.control()
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		_, err := PauseRun(ctx, tx, child, s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT, "look")
		return err
	})
	e.complete(e.runningTask(), map[string][]byte{"out": []byte("value")})
	e.waitRun("the child's safe point", child, 20*time.Second, func(run *s4wave_flowgraph.FlowgraphRun) bool {
		return run.GetPause().GetSafePointReached()
	})

	// Resume it and wait for its second Step.
	e.exec(func(ctx context.Context, tx world.WorldState) error { return ResumeRun(ctx, tx, child) })
	e.waitRun("the child's second Step", child, 20*time.Second, func(run *s4wave_flowgraph.FlowgraphRun) bool {
		return len(run.GetActivations()) == 2
	})
}
