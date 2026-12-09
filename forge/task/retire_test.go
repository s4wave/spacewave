package forge_task_test

import (
	"slices"
	"testing"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_tx "github.com/s4wave/spacewave/forge/task/tx"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_world "github.com/s4wave/spacewave/forge/world"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
)

// TestRetireTaskPreservesDrainAndHistory retires a complete Task while its
// Execution is still draining, then detaches the Execution at completion.
func TestRetireTaskPreservesDrainAndHistory(t *testing.T) {
	// Create one assigned Task and its complete Pass with a pending Execution.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	sender := tb.Volume.GetPeerID()
	const taskKey, passKey, executionKey, siblingKey = "task/retire", "pass/retire", "execution/retire", "task/live"
	target := &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}
	for _, key := range []string{taskKey, siblingKey} {
		object, _, err := forge_task.CreateTaskWithTarget(ctx, tb.WorldState, sender, key, "test", target, sender, 1, nil, timestamp.Now())
		world.ReleaseObjectState(object)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Create an assigned Pass and its unfinished Execution.
	passObject, _, err := forge_pass.CreatePassWithTarget(ctx, tb.WorldState, sender, passKey, nil, target, 1, 1, sender.String(), nil, timestamp.Now())
	world.ReleaseObjectState(passObject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := forge_execution.CreateExecutionWithTarget(ctx, tb.WorldState, sender, executionKey, sender, nil, target, nil, timestamp.Now()); err != nil {
		t.Fatal(err)
	}

	// Retain the Task and attempt graph while writing terminal result bodies.
	for _, link := range []world.GraphQuad{forge_task.NewTaskToPassQuad(taskKey, passKey, 1), forge_pass.NewPassToExecutionQuad(passKey, executionKey)} {
		if err := tb.WorldState.SetGraphQuad(ctx, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{taskKey, passKey} {
		if _, _, err := world.AccessWorldObject(ctx, tb.WorldState, key, true, func(cursor *block.Cursor) error {
			// Store terminal bodies without changing their original peer assignment.
			if key == taskKey {
				body, err := forge_task.UnmarshalTask(ctx, cursor)
				if err != nil {
					return err
				}
				body.TaskState = forge_task.State_TaskState_COMPLETE
				body.PassNonce = 1
				body.Result = forge_value.NewResultWithError(errors.New("task failed"))
				cursor.SetBlock(body, true)
				return nil
			}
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
	}

	// Reject another sender before any retirement edges or assignments change.
	other, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := forge_task.RetireTask(ctx, tb.WorldState, taskKey, other.GetPeerID()); err == nil {
		t.Fatal("foreign sender retired assigned work")
	}
	keypairKey := identity_world.NewKeypairKey(sender.String())
	assigned, err := forge_world.ListKeypairObjects(ctx, tb.WorldState, keypairKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(assigned) != 4 {
		t.Fatalf("rejected retirement changed assignments: %v", assigned)
	}

	// Retire twice: only the pending Execution and sibling retain worker demand.
	for range 2 {
		if err := forge_task.RetireTask(ctx, tb.WorldState, taskKey, sender); err != nil {
			t.Fatal(err)
		}
	}
	assigned, err = forge_world.ListKeypairObjects(ctx, tb.WorldState, keypairKey)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(assigned, []string{executionKey, siblingKey}) {
		t.Fatalf("draining assignments = %v", assigned)
	}

	// Write the final Execution result before releasing its retirement demand.
	if _, _, err := world.AccessWorldObject(ctx, tb.WorldState, executionKey, true, func(cursor *block.Cursor) error {
		// Preserve the Execution's assigned peer while storing its final result.
		body, err := forge_execution.UnmarshalExecution(ctx, cursor)
		if err != nil {
			return err
		}
		body.ExecutionState = forge_execution.State_ExecutionState_COMPLETE
		body.Result = forge_value.NewResultWithSuccess()
		cursor.SetBlock(body, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if retired, err := forge_task.ReconcileRetiredObject(ctx, tb.WorldState, executionKey); err != nil || !retired {
		t.Fatalf("completion retirement = %v, %v", retired, err)
	}
	assigned, err = forge_world.ListKeypairObjects(ctx, tb.WorldState, keypairKey)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(assigned, []string{siblingKey}) {
		t.Fatalf("settled assignments = %v", assigned)
	}

	// Historical results, peer authorization and Task-to-Execution edges survive.
	passes, err := forge_task.ListTaskPasses(ctx, tb.WorldState, taskKey)
	if err != nil || !slices.Equal(passes, []string{passKey}) {
		t.Fatalf("Pass history = %v, %v", passes, err)
	}
	executions, err := forge_pass.ListPassExecutions(ctx, tb.WorldState, passKey)
	if err != nil || !slices.Equal(executions, []string{executionKey}) {
		t.Fatalf("Execution history = %v, %v", executions, err)
	}
	body, err := world.LookupObjectBody[forge_execution.Execution](ctx, tb.WorldState, executionKey)
	if err != nil {
		t.Fatal(err)
	}
	if !body.GetResult().GetSuccess() || body.GetPeerId() != sender.String() {
		t.Fatal("retirement changed historical result or peer")
	}
	if err := body.CheckPeerID(other.GetPeerID()); err == nil {
		t.Fatal("retirement opened historical Execution authorization")
	}

	// Reactivation restores only the Task, leaving its settled attempts retired.
	if _, err := task_tx.NewTxRetry(taskKey, 1, nil).ApplyWorldOp(ctx, tb.Logger, tb.WorldState, sender); err != nil {
		t.Fatal(err)
	}
	assigned, err = forge_world.ListKeypairObjects(ctx, tb.WorldState, keypairKey)
	if err != nil || !slices.Equal(assigned, []string{siblingKey, taskKey}) {
		t.Fatalf("reactivated assignments = %v, %v", assigned, err)
	}
}

// TestRetireTaskReleasesSupersededHistory checks that superseded attempts lose
// worker demand without RetireTask walking them, and that no unfinished or
// current attempt of a live Task loses its worker.
func TestRetireTaskReleasesSupersededHistory(t *testing.T) {
	// Create a running Task whose third Pass is current.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws, sender := tb.WorldState, tb.Volume.GetPeerID()
	target := &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}
	const taskKey = "task/history"
	object, _, err := forge_task.CreateTaskWithTarget(ctx, ws, sender, taskKey, "test", target, sender, 1, nil, timestamp.Now())
	world.ReleaseObjectState(object)
	if err != nil {
		t.Fatal(err)
	}
	setTask(t, tb, taskKey, forge_task.State_TaskState_RUNNING, 3)

	// Pass 1 and its Execution are settled. Pass 2 is complete but its
	// Execution is still unfinished, which TxStart never admits and retirement
	// must not trust. Pass 3 and its Execution are running.
	passKeys := []string{"pass/history/1", "pass/history/2", "pass/history/3"}
	execKeys := []string{"execution/history/1", "execution/history/2", "execution/history/3"}
	for i, passKey := range passKeys {
		nonce := uint64(i + 1)
		passObject, _, err := forge_pass.CreatePassWithTarget(ctx, ws, sender, passKey, nil, target, nonce, 1, sender.String(), nil, timestamp.Now())
		world.ReleaseObjectState(passObject)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := forge_execution.CreateExecutionWithTarget(ctx, ws, sender, execKeys[i], sender, nil, target, nil, timestamp.Now()); err != nil {
			t.Fatal(err)
		}
		if err := world_parent.SetObjectParent(ctx, ws, passKey, taskKey, false); err != nil {
			t.Fatal(err)
		}
		if err := world_parent.SetObjectParent(ctx, ws, execKeys[i], passKey, false); err != nil {
			t.Fatal(err)
		}
		for _, link := range []world.GraphQuad{forge_task.NewTaskToPassQuad(taskKey, passKey, nonce), forge_pass.NewPassToExecutionQuad(passKey, execKeys[i])} {
			if err := ws.SetGraphQuad(ctx, link); err != nil {
				t.Fatal(err)
			}
		}
	}
	setPassComplete(t, tb, passKeys[0])
	setPassComplete(t, tb, passKeys[1])
	setExecutionComplete(t, tb, execKeys[0])

	// Reconcile every attempt as its worker's tracker would.
	reconcile := func(want map[string]bool) {
		t.Helper()
		for key, released := range want {
			got, err := forge_task.ReconcileRetiredObject(ctx, ws, key)
			if err != nil || got != released {
				t.Fatalf("reconcile %s = %v, %v; want %v", key, got, err, released)
			}
		}
	}
	reconcile(map[string]bool{
		taskKey:     false,
		passKeys[0]: true,
		execKeys[0]: true,
		passKeys[1]: true,
		execKeys[1]: false,
		passKeys[2]: false,
		execKeys[2]: false,
	})

	// A complete current Pass of a live Task keeps its worker.
	setPassComplete(t, tb, passKeys[2])
	setExecutionComplete(t, tb, execKeys[2])
	reconcile(map[string]bool{passKeys[2]: false, execKeys[2]: false})

	// Retiring the complete Task marks only the Task and its current attempt.
	setTask(t, tb, taskKey, forge_task.State_TaskState_COMPLETE, 3)
	if err := forge_task.RetireTask(ctx, ws, taskKey, sender); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{taskKey, passKeys[2], execKeys[2], passKeys[1], execKeys[1]} {
		quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(key, forge_task.PredObjectRetired.String(), key, ""), 1)
		if err != nil {
			t.Fatal(err)
		}
		want := key == taskKey || key == passKeys[2] || key == execKeys[2]
		if (len(quads) != 0) != want {
			t.Fatalf("%s retirement mark = %v, want %v", key, len(quads) != 0, want)
		}
	}

	// Only the unfinished superseded Execution still holds a worker.
	assigned, err := forge_world.ListKeypairObjects(ctx, ws, identity_world.NewKeypairKey(sender.String()))
	if err != nil || !slices.Equal(assigned, []string{execKeys[1]}) {
		t.Fatalf("assignments = %v, %v", assigned, err)
	}
}

// setTask stores a Task state and Pass nonce.
func setTask(t *testing.T, tb *world_testbed.Testbed, key string, state forge_task.State, nonce uint64) {
	t.Helper()
	if _, _, err := world.AccessWorldObject(t.Context(), tb.WorldState, key, true, func(cursor *block.Cursor) error {
		body, err := forge_task.UnmarshalTask(t.Context(), cursor)
		if err != nil {
			return err
		}
		body.TaskState, body.PassNonce = state, nonce
		if state == forge_task.State_TaskState_COMPLETE {
			body.Result = forge_value.NewResultWithSuccess()
		}
		cursor.SetBlock(body, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// setPassComplete stores a successful terminal Pass body.
func setPassComplete(t *testing.T, tb *world_testbed.Testbed, key string) {
	t.Helper()
	if _, _, err := world.AccessWorldObject(t.Context(), tb.WorldState, key, true, func(cursor *block.Cursor) error {
		body, err := forge_pass.UnmarshalPass(t.Context(), cursor)
		if err != nil {
			return err
		}
		body.PassState, body.Result = forge_pass.State_PassState_COMPLETE, forge_value.NewResultWithSuccess()
		cursor.SetBlock(body, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// setExecutionComplete stores a successful terminal Execution body.
func setExecutionComplete(t *testing.T, tb *world_testbed.Testbed, key string) {
	t.Helper()
	if _, _, err := world.AccessWorldObject(t.Context(), tb.WorldState, key, true, func(cursor *block.Cursor) error {
		body, err := forge_execution.UnmarshalExecution(t.Context(), cursor)
		if err != nil {
			return err
		}
		body.ExecutionState, body.Result = forge_execution.State_ExecutionState_COMPLETE, forge_value.NewResultWithSuccess()
		cursor.SetBlock(body, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
