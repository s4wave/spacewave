//go:build !js

package flowgraph_run

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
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

// stage stores a blob without a World transaction and returns its block.
func (e *finishEnv) stage(data []byte) *block.BlockRef {
	e.Helper()
	stage, err := e.tb.Engine.StageWorldState(e.ctx)
	if err != nil {
		e.Fatal(err)
	}
	e.Cleanup(stage.Release)
	ref, err := e.blob(e.ctx, stage, data)
	if err != nil {
		e.Fatal(err)
	}
	return ref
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

// TestLateBlockFinishesActivation completes a Task whose routing key lies in a
// block that is not stored yet. The run changes nothing until the block arrives,
// which moves no World revision, and then finishes the activation once.
func TestLateBlockFinishesActivation(t *testing.T) {
	for _, kind := range finishKinds {
		t.Run(kind, func(t *testing.T) {
			// Learn the key's block from another World with the same storage key.
			key := []byte("late topic")
			late := newFinishEnv(t).stage(key)

			// Complete the Task without the block.
			e := newFinishEnv(t)
			e.late = late
			e.start(finishNodes{"work": e.work(kind, nil, nil), "next": e.step([]string{"in"}, []string{"done"})},
				finishConnections{"next": finishConnect("work", "result", "next", "in")})
			before := e.readRun(finishRunKey)
			e.complete(e.runningTask(), finishOutputs(kind, []byte("value"), map[string][]byte{s4wave_flowgraph.KeyOutputName: nil}))
			if err := e.advance(); !errors.Is(err, block.ErrNotFound) {
				t.Fatalf("advance without the block returned %v, want %v", err, block.ErrNotFound)
			}
			if run := e.readRun(finishRunKey); !run.EqualVT(before) {
				t.Fatalf("run changed without the block from %v to %v", before, run)
			}

			// Let the controller fail, then store the block alone.
			seqno, err := e.tb.WorldState.GetSeqno(e.ctx)
			if err != nil {
				t.Fatal(err)
			}
			e.control()
			time.Sleep(200 * time.Millisecond)
			if stored := e.stage(key); !stored.EqualVT(late) {
				t.Fatalf("stored %v, want %v", stored, late)
			}
			if after, err := e.tb.WorldState.GetSeqno(e.ctx); err != nil || after != seqno {
				t.Fatalf("storing the block moved the World from %d to %d, %v", seqno, after, err)
			}

			// The run finishes the activation and starts the next Step once.
			e.waitRun("the next Step", finishRunKey, 20*time.Second, func(run *s4wave_flowgraph.FlowgraphRun) bool {
				return len(run.GetActivations()) == 2
			})
			if got := e.readRun(finishRunKey).GetActivations()[1].GetInputs()[0].GetKey(); got != string(key) {
				t.Errorf("next Step's key = %q, want %q", got, key)
			}
		})
	}
}

// TestFailingRunKeepsTrying fails every pass of a run for two hours. The passes
// slow down to one in 20 seconds and never stop, and a pass that succeeds makes
// the next failure retry at once again.
func TestFailingRunKeepsTrying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Wait out each delay of the controller's own pacing.
		c := NewController(logrus.NewEntry(logrus.New()), nil, NewConfig("engine", finishRunKey))
		first := c.retry.NextBackOff()
		for start := time.Now(); time.Since(start) < 2*time.Hour; {
			delay := c.retry.NextBackOff()
			if delay <= 0 || delay > 20*time.Second {
				t.Fatalf("delay after %v = %v, want at most 20s", time.Since(start), delay)
			}
			time.Sleep(delay)
		}

		// Start over after a success.
		c.retry.Reset()
		if again := c.retry.NextBackOff(); again != first || first >= time.Second {
			t.Errorf("first delay = %v, then %v after a success", first, again)
		}
	})
}
