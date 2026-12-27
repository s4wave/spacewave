package worker_controller_test

import (
	"context"
	"slices"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_tx "github.com/s4wave/spacewave/forge/task/tx"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_value "github.com/s4wave/spacewave/forge/value"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
)

// retireRetryTaskKey is the retired Task the retry tests reopen.
const retireRetryTaskKey = "task/retire-retry"

// retryAfterBodyRead is a WorldState that commits a retry once, right after the
// first body read, when the tracker has seen a complete Task and has not yet
// released it.
type retryAfterBodyRead struct {
	world.WorldState
	// retry commits the concurrent write.
	retry func() error
	// ran is set once retry has run.
	ran bool
}

// GetObjectBodiesBatchPage commits the retry after the first body read.
func (s *retryAfterBodyRead) GetObjectBodiesBatchPage(ctx context.Context, keys []string, byteBudget int) ([]*world.ObjectBody, uint32, uint64, error) {
	// Finish the read of the complete body before the retry replaces it.
	bodies, next, seqno, err := s.WorldState.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
	if err != nil || s.ran {
		return bodies, next, seqno, err
	}

	// Commit the retry between the release decision and the release.
	s.ran = true
	return bodies, next, seqno, s.retry()
}

// TestRetryDuringReleaseKeepsWorker requires a retry that commits after a
// tracker decided to release its complete Task, and before it did, to leave the
// reopened Task assigned and executing.
func TestRetryDuringReleaseKeepsWorker(t *testing.T) {
	// Commit the retry from inside the tracker's release decision.
	ctx := t.Context()
	tb, ctrl, sender := setupFailedRetiredTask(t)
	racing := &retryAfterBodyRead{WorldState: tb.WorldState, retry: func() error {
		return retryTask(ctx, tb, sender)
	}}
	objType, watching, err := ctrl.ProcessAssignedObject(ctx, racing, retireRetryTaskKey)
	if err != nil {
		t.Fatal(err)
	}
	if !racing.ran {
		t.Fatal("the tracker never read the Task body")
	}

	// The reopened Task keeps its worker and its controller.
	if !taskAssigned(t, tb, sender) {
		t.Fatal("the release deleted the assignment the retry needs")
	}
	if objType != forge_task.TaskTypeID || !watching {
		t.Fatalf("reopened Task runs %q, watching %v", objType, watching)
	}
}

// TestRetryAfterReleaseRestartsTask requires a Task retried after its tracker
// released it to run again when the Worker's watch loop saw both changes in one
// run, so its assigned keys never changed.
func TestRetryAfterReleaseRestartsTask(t *testing.T) {
	// Run the Task's tracker until it releases the Task.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tb, ctrl, sender := setupFailedRetiredTask(t)
	ctrl.SyncTrackers(ctx, []string{retireRetryTaskKey})
	waitWorld(ctx, t, tb, func() bool { return !taskAssigned(t, tb, sender) })

	// Reopen the Task, then sync the same keys the previous run had.
	if err := retryTask(ctx, tb, sender); err != nil {
		t.Fatal(err)
	}
	ctrl.SyncTrackers(ctx, []string{retireRetryTaskKey})

	// The Task controller admits the next Pass.
	waitWorld(ctx, t, tb, func() bool {
		body, err := forge_task.LookupTaskBody(ctx, tb.WorldState, retireRetryTaskKey)
		if err != nil {
			t.Fatal(err)
		}
		return body.GetPassNonce() == 2
	})
}

// setupFailedRetiredTask creates a retired Task whose only Pass failed, still
// assigned to the testbed peer, and a Worker controller that is not running.
func setupFailedRetiredTask(t *testing.T) (*testbed.Testbed, *worker_controller.Controller, peer.ID) {
	// Resolve Forge operations for the Task controller.
	t.Helper()
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	releaseOps, err := tb.Bus.AddController(ctx, world.NewLookupOpController("retire-retry-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOps)

	// Create the Task and its first Pass.
	const passKey = "pass/retire-retry"
	sender := tb.Volume.GetPeerID()
	target := &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}
	taskObj, _, err := forge_task.CreateTaskWithTarget(ctx, tb.WorldState, sender, retireRetryTaskKey, "retry", target, sender, 1, nil, timestamp.Now())
	world.ReleaseObjectState(taskObj)
	if err != nil {
		t.Fatal(err)
	}

	// Link its first Pass.
	passObj, _, err := forge_pass.CreatePassWithTarget(ctx, tb.WorldState, sender, passKey, nil, target, 1, 1, sender.String(), nil, timestamp.Now())
	world.ReleaseObjectState(passObj)
	if err != nil {
		t.Fatal(err)
	}
	if err := tb.WorldState.SetGraphQuad(ctx, forge_task.NewTaskToPassQuad(retireRetryTaskKey, passKey, 1)); err != nil {
		t.Fatal(err)
	}

	// Retire the unfinished Task, which keeps its assignment.
	if err := forge_task.RetireTask(ctx, tb.WorldState, retireRetryTaskKey, sender); err != nil {
		t.Fatal(err)
	}

	// Fail the Pass and then the Task.
	if _, _, err := world.AccessWorldObject(ctx, tb.WorldState, passKey, true, func(cursor *block.Cursor) error {
		// Record the Pass's failed result.
		body, err := forge_pass.UnmarshalPass(ctx, cursor)
		if err != nil {
			return err
		}
		body.PassState = forge_pass.State_PassState_COMPLETE
		body.Result = forge_value.NewResultWithError(errors.New("pass failed"))
		cursor.SetBlock(body, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := world.AccessWorldObject(ctx, tb.WorldState, retireRetryTaskKey, true, func(cursor *block.Cursor) error {
		// Record the Task's failed result at that Pass.
		body, err := forge_task.UnmarshalTask(ctx, cursor)
		if err != nil {
			return err
		}
		body.TaskState = forge_task.State_TaskState_COMPLETE
		body.PassNonce = 1
		body.Result = forge_value.NewResultWithError(errors.New("task failed"))
		cursor.SetBlock(body, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Build the Worker controller without starting its watch loop.
	ctrl := worker_controller.NewController(tb.Logger, tb.Bus, worker_controller.NewConfig(tb.EngineID, "worker/retire-retry", sender, true))
	return tb, ctrl, sender
}

// retryTask reopens the failed Task in one transaction.
func retryTask(ctx context.Context, tb *testbed.Testbed, sender peer.ID) error {
	return world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		_, err := task_tx.NewTxRetry(retireRetryTaskKey, 1, nil).ApplyWorldOp(ctx, tb.Logger, tx, sender)
		return err
	})
}

// taskAssigned reports whether the Task is assigned to the peer's keypair.
func taskAssigned(t *testing.T, tb *testbed.Testbed, id peer.ID) bool {
	t.Helper()
	assigned, err := forge_world.ListKeypairObjects(t.Context(), tb.WorldState, identity_world.NewKeypairKey(id.String()))
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(assigned, retireRetryTaskKey)
}

// waitWorld waits for done to report true, checking after each World change.
func waitWorld(ctx context.Context, t *testing.T, tb *testbed.Testbed, done func() bool) {
	t.Helper()
	for {
		// Read the change cursor first, so a change during the check wakes it.
		seqno, err := tb.Engine.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if done() {
			return
		}
		if _, err := tb.Engine.WaitSeqno(ctx, seqno+1); err != nil {
			t.Fatal(err)
		}
	}
}

// _ is a type assertion
var _ world.WorldState = (*retryAfterBodyRead)(nil)
