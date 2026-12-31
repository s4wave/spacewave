package execution_controller

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_tx "github.com/s4wave/spacewave/forge/execution/tx"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// reassign removes the fixture's Execution and creates it again under the same
// key in one transaction, so a World watch may report only the new Execution.
func (f *leaseLossFixture) reassign(t *testing.T) {
	// Create the second Execution for the target of the first.
	t.Helper()
	ctx, key, peerID := t.Context(), f.conf.GetObjectKey(), f.tb.Volume.GetPeerID()
	err := world.ExecTransaction(ctx, f.tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		if _, err := ws.DeleteObject(ctx, key); err != nil {
			return err
		}
		_, err := forge_execution.CreateExecutionWithTarget(ctx, ws, peerID, key, peerID, forge_target.NewValueSet(), &forge_target.Target{
			Exec: &forge_target.Exec{Controller: &configset_proto.ControllerConfig{Id: "test/lease-loss-target", Rev: 1}},
		}, nil, timestamp.Now())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// lookup returns the fixture's Execution.
func (f *leaseLossFixture) lookup(t *testing.T) *forge_execution.Execution {
	// Read the Execution's current state.
	t.Helper()
	state, obj, err := forge_execution.LookupExecution(t.Context(), f.tb.WorldState, f.conf.GetObjectKey())
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// TestReplacedExecutionRefusesLateWrites delivers each write of a removed
// Execution to the Execution created again under its key.
//
// The order of events is: the controller claims the first Execution; the
// Execution is removed and created again; the controller claims the second one
// before it stops the first one's run; the first run's write arrives.
func TestReplacedExecutionRefusesLateWrites(t *testing.T) {
	for _, tc := range []struct {
		// name identifies the late write.
		name string
		// write is the late write of the attempt that execConf describes.
		write func(ctx context.Context, c *Controller, execConf *ExecConfig, handle *execControllerHandle) error
	}{
		{name: "completion", write: func(ctx context.Context, c *Controller, execConf *ExecConfig, _ *execControllerHandle) error {
			return c.completeExecution(ctx, execConf, context.Background(), nil)
		}},
		{name: "outputs", write: func(ctx context.Context, _ *Controller, execConf *ExecConfig, handle *execControllerHandle) error {
			late := forge_value.NewValueWithBlockRef("late", execConf.GetExecution().GetTargetRef())
			return handle.SetOutputs(ctx, forge_value.ValueSlice{late}, true)
		}},
		{name: "log", write: func(ctx context.Context, _ *Controller, _ *ExecConfig, handle *execControllerHandle) error {
			return handle.WriteLog(ctx, "info", "late")
		}},
		{name: "wait", write: func(ctx context.Context, _ *Controller, _ *ExecConfig, handle *execControllerHandle) error {
			return handle.SetWaiting(ctx, forge_target.NewPluginWaiting("late"))
		}},
		{name: "renewal", write: func(ctx context.Context, c *Controller, execConf *ExecConfig, _ *execControllerHandle) error {
			worker, release := c.acquireClaimWorker()
			defer release()
			return worker.renew(ctx, c.conf.GetObjectKey(), execConf.GetExecution().GetClaim(), time.Now().Add(time.Hour), c.peerID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Reconcile the controller by hand, to hold it between two steps.
			ctx := t.Context()
			f := newLeaseLossFixture(t, nil)
			ctrl := NewController(f.tb.Logger, f.tb.Bus, f.conf)
			ctrl.busEngine.SetContext(ctx)
			process := func() *ExecConfig {
				// Read the current Execution revision.
				t.Helper()
				obj, err := world.MustGetObject(ctx, f.tb.WorldState, f.conf.GetObjectKey())
				if err != nil {
					t.Fatal(err)
				}
				defer world.ReleaseObjectState(obj)
				ref, rev, err := obj.GetRootRef(ctx)
				if err != nil {
					t.Fatal(err)
				}

				// Reconcile it without applying the result to the running routine.
				execConf, _, _, err := ctrl.processExecutionState(ctx, f.tb.Logger, f.tb.WorldState, obj, ref, rev)
				if err != nil {
					t.Fatal(err)
				}
				return execConf
			}

			// Claim the first Execution and grant its run a handle.
			process()
			first := process()
			if first == nil {
				t.Fatal("controller did not run its claim")
			}
			handle := newExecControllerHandle(ctx, ctrl, ctrl.ws, ctrl.ws, first.GetExecution().GetTimestamp(), first.GetExecution().GetClaim())

			// Replace the Execution and claim the second one.
			f.reassign(t)
			process()
			before := f.lookup(t)
			if before.GetExecutionState() != forge_execution.State_ExecutionState_RUNNING || before.GetClaim().GetEpoch() != 1 {
				t.Fatalf("second Execution was not claimed: %v", before)
			}

			// Deliver the first run's write late, and require it to change nothing.
			if err := tc.write(ctx, ctrl, first, handle); !execution_tx.IsClaimFenced(err) {
				t.Errorf("late %s = %v, want a claim refusal", tc.name, err)
			}
			if after := f.lookup(t); !after.EqualVT(before) {
				t.Fatalf("late %s changed the second Execution from %v to %v", tc.name, before, after)
			}

			// The second Execution settles under its own claim.
			if err := ctrl.completeExecution(ctx, process(), context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			if state := f.lookup(t); !state.GetResult().IsSuccessful() {
				t.Fatalf("second Execution settled as %v", state)
			}
		})
	}
}

// TestRemovedExecutionRunsAgain removes a running Execution, creates it again
// under the same key while the first run drains, and requires the same
// controller to run and settle the second one. An unrelated Execution of the
// Worker settles meanwhile.
func TestRemovedExecutionRunsAgain(t *testing.T) {
	for _, tc := range []struct {
		// name identifies the state the first Execution is removed in.
		name string
		// cancel cancels the first Execution before its removal.
		cancel bool
	}{
		{name: "running"},
		{name: "canceling", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Start an Execution whose target takes a while to drain.
				const drain = 3 * time.Second
				f := newLeaseLossFixture(t, func(ctx context.Context) error {
					<-ctx.Done()
					time.Sleep(drain)
					return ctx.Err()
				})
				ctx := t.Context()
				_, ref, err := StartControllerWithConfig(ctx, f.tb.Bus, f.conf)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(ref.Release)
				<-f.handler.started

				// Cancel it when requested, then remove it and create it again.
				if tc.cancel {
					obj, err := world.MustGetObject(ctx, f.tb.WorldState, f.conf.GetObjectKey())
					if err != nil {
						t.Fatal(err)
					}
					applyClaimed(t, f.tb.Volume.GetPeerID(), obj, execution_tx.NewTxCancel())
					world.ReleaseObjectState(obj)
					synctest.Wait()
				}
				f.reassign(t)

				// Run an unrelated Execution while the first run still drains.
				unrelated := &leaseLossFixture{tb: f.tb, handler: f.handler, conf: f.conf.CloneVT()}
				unrelated.conf.ObjectKey = "test/unrelated-execution"
				unrelated.conf.ClaimId = unrelated.conf.BuildUniqueID()
				unrelated.reassign(t)
				_, unrelatedRef, err := StartControllerWithConfig(ctx, f.tb.Bus, unrelated.conf)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(unrelatedRef.Release)
				waitCtx, stop := context.WithTimeout(ctx, time.Minute)
				defer stop()
				if _, err := forge_execution.WaitExecutionComplete(waitCtx, f.tb.Logger, f.tb.WorldState, unrelated.conf.GetObjectKey()); err != nil {
					t.Fatal(err)
				}
				select {
				case <-f.handler.drained:
					t.Fatal("unrelated Execution waited for the removed run")
				default:
				}

				// Require one more run and one successful result.
				state, err := forge_execution.WaitExecutionComplete(waitCtx, f.tb.Logger, f.tb.WorldState, f.conf.GetObjectKey())
				if err != nil {
					t.Fatalf("second Execution did not settle: %v", err)
				}
				if !state.GetResult().IsSuccessful() || state.GetClaim().GetEpoch() != 1 {
					t.Fatalf("second Execution settled as %v", state)
				}
				if got := f.handler.runs.Load(); got != 3 {
					t.Fatalf("target runs = %d, want 3", got)
				}
			})
		})
	}
}

// TestReassignedExecutionWaitsForDrain releases the controller of a running
// Execution, as a Worker does when an assignment ends, and starts another one
// while the first run still drains. It requires the second run to start only
// after the first one ended.
func TestReassignedExecutionWaitsForDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start an Execution whose target takes a while to drain.
		const drain = 3 * time.Second
		f := newLeaseLossFixture(t, func(ctx context.Context) error {
			<-ctx.Done()
			time.Sleep(drain)
			return ctx.Err()
		})
		ctx := t.Context()
		_, first, err := StartControllerWithConfig(ctx, f.tb.Bus, f.conf)
		if err != nil {
			t.Fatal(err)
		}
		<-f.handler.started

		// Release the controller and wait until the bus canceled it.
		first.Release()
		time.Sleep(time.Second)

		// Start another controller, which resumes the same claim.
		_, second, err := StartControllerWithConfig(ctx, f.tb.Bus, f.conf)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(second.Release)
		synctest.Wait()
		if got := f.handler.runs.Load(); got != 1 {
			t.Errorf("target runs while the first one drains = %d, want 1", got)
		}

		// Require the second run to settle the Execution under the resumed claim.
		<-f.handler.drained
		waitCtx, stop := context.WithTimeout(ctx, time.Minute)
		defer stop()
		state, err := forge_execution.WaitExecutionComplete(waitCtx, f.tb.Logger, f.tb.WorldState, f.conf.GetObjectKey())
		if err != nil {
			t.Fatal(err)
		}
		if !state.GetResult().IsSuccessful() || state.GetClaim().GetEpoch() != 1 {
			t.Fatalf("Execution settled as %v", state)
		}
		if got := f.handler.runs.Load(); got != 2 {
			t.Fatalf("target runs = %d, want 2", got)
		}
	})
}

// TestSettledExecutionStartsNoRun lets the first run of an Execution settle it
// while a second controller waits for that run to drain, and requires the second
// one to start no target even before it observes the result.
func TestSettledExecutionStartsNoRun(t *testing.T) {
	// Drive two controllers of one Worker by hand.
	ctx := t.Context()
	drain := make(chan struct{})
	f := newLeaseLossFixture(t, func(ctx context.Context) error {
		<-ctx.Done()
		<-drain
		return ctx.Err()
	})
	workers := newClaimWorkers(f.tb.Bus)
	obj, err := world.MustGetObject(ctx, f.tb.WorldState, f.conf.GetObjectKey())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { world.ReleaseObjectState(obj) })
	start := func(ctx context.Context) *Controller {
		// Reconcile until the controller starts the run of its claim.
		t.Helper()
		ctrl := newController(f.tb.Logger, f.tb.Bus, f.conf, workers)
		ctrl.busEngine.SetContext(ctx)
		ctrl.execRoutine.SetContext(ctx, true)
		for ctrl.execRoutine.GetState() == nil {
			ref, rev, err := obj.GetRootRef(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ctrl.ProcessState(ctx, f.tb.Logger, f.tb.WorldState, obj, ref, rev); err != nil {
				t.Fatal(err)
			}
		}
		return ctrl
	}

	// Cancel the first controller while its target runs, and start the second.
	firstCtx, stopFirst := context.WithCancel(ctx)
	start(firstCtx)
	<-f.handler.started
	stopFirst()
	second := start(ctx)

	// Settle the Execution as the first run ends.
	applyClaimed(t, f.tb.Volume.GetPeerID(), obj, execution_tx.NewTxComplete(forge_value.NewResultWithSuccess(), f.lookup(t).GetClaim()))
	close(drain)

	// Require the second run to end without starting its target.
	if err := second.execRoutine.WaitExited(ctx, false, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.handler.runs.Load(); got != 1 {
		t.Fatalf("target runs = %d, want 1", got)
	}
}
