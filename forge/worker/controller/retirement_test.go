package worker_controller_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	"github.com/sirupsen/logrus"
)

// TestWorkerRetiresExecutionAfterFinalResult exercises retirement requested
// before a pending Task creates its Pass and Execution and writes final results.
func TestWorkerRetiresExecutionAfterFinalResult(t *testing.T) {
	// Seed pending Task demand and the persistent retirement request.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	sender := workerPeer.GetPeerID()

	// Request retirement before the worker admits any attempts.
	const taskKey = "task/retirement"
	object, _, err := forge_task.CreateTaskWithTarget(ctx, tb.WorldState, sender, taskKey, "retirement", &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}, sender, 1, nil, timestamp.Now())
	world.ReleaseObjectState(object)
	if err != nil {
		t.Fatal(err)
	}
	if err := forge_task.RetireTask(ctx, tb.WorldState, taskKey, sender); err != nil {
		t.Fatal(err)
	}

	// Supply the actual Worker peer and World operation resolver.
	keypair, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, tb.WorldState, "worker/retirement", "retirement", []*identity.Keypair{keypair}, sender); err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, workerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releasePeer)

	// Register Forge operation decoding for the real execution controller.
	releaseOps, err := tb.Bus.AddController(ctx, world.NewLookupOpController("retirement-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOps)

	// Retain real Worker demand while the Execution writes its final result.
	_, reference, err := worker_controller.StartControllerWithConfig(ctx, tb.Bus, worker_controller.NewConfig(tb.EngineID, "worker/retirement", sender, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reference.Release)
	keypairKey := identity_world.NewKeypairKey(sender.String())
	for {
		// Observe assignment and its notification cursor in one World snapshot.
		var seqno uint64
		var assigned []string
		if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
			// Read worker demand and its change cursor atomically.
			var err error
			seqno, err = ws.GetSeqno(ctx)
			if err != nil {
				return err
			}
			assigned, err = forge_world.ListKeypairObjects(ctx, ws, keypairKey)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if slices.Equal(assigned, []string{"worker/retirement"}) {
			break
		}

		// Wait for the owning World's revision, without polling completion.
		if _, err := tb.Engine.WaitSeqno(ctx, seqno+1); err != nil {
			t.Fatal(err)
		}
	}

	// Retirement includes attempts created after the initial request.
	passes, err := forge_task.ListTaskPasses(ctx, tb.WorldState, taskKey)
	if err != nil || len(passes) != 1 {
		t.Fatalf("retired Pass history = %v, %v", passes, err)
	}
	executions, err := forge_pass.ListPassExecutions(ctx, tb.WorldState, passes[0])
	if err != nil || len(executions) != 1 {
		t.Fatalf("retired Execution history = %v, %v", executions, err)
	}

	// Detachment requires the durable result and preserves assigned peer authority.
	body, err := world.LookupObjectBody[forge_execution.Execution](ctx, tb.WorldState, executions[0])
	if err != nil {
		t.Fatal(err)
	}
	if !body.IsComplete() || !body.GetResult().GetSuccess() || body.GetPeerId() != sender.String() {
		t.Fatalf("detached Execution lost its final result or peer: %v", body)
	}
}

// TestWorkerBatchRetiresCompletedAssignments verifies that a Worker controller
// drains an untracked backlog of superseded Passes in batched write commits
// before spawning object trackers, while leaving the live Task and current Pass
// assigned.
func TestWorkerBatchRetiresCompletedAssignments(t *testing.T) {
	// Seed a complete Task with 24 superseded Passes and 1 current Pass.
	const totalPasses = 25
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	sender := workerPeer.GetPeerID()
	target := &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}

	// Create the Task and mark its latest pass nonce as totalPasses.
	const taskKey = "task/batch"
	obj, _, err := forge_task.CreateTaskWithTarget(ctx, tb.WorldState, sender, taskKey, "batch", target, sender, 1, nil, timestamp.Now())
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := world.AccessWorldObject(ctx, tb.WorldState, taskKey, true, func(cursor *block.Cursor) error {
		body, err := forge_task.UnmarshalTask(ctx, cursor)
		if err != nil {
			return err
		}
		body.TaskState = forge_task.State_TaskState_COMPLETE
		body.PassNonce = totalPasses
		body.Result = forge_value.NewResultWithSuccess()
		cursor.SetBlock(body, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Create all 25 completed Passes linked to the Task and worker keypair.
	for i := 1; i <= totalPasses; i++ {
		passKey := fmt.Sprintf("pass/batch/%02d", i)
		pobj, _, err := forge_pass.CreatePassWithTarget(ctx, tb.WorldState, sender, passKey, nil, target, uint64(i), 1, sender.String(), nil, timestamp.Now())
		world.ReleaseObjectState(pobj)
		if err != nil {
			t.Fatal(err)
		}
		if err := world_parent.SetObjectParent(ctx, tb.WorldState, passKey, taskKey, false); err != nil {
			t.Fatal(err)
		}
		if err := tb.WorldState.SetGraphQuad(ctx, forge_task.NewTaskToPassQuad(taskKey, passKey, uint64(i))); err != nil {
			t.Fatal(err)
		}
		if _, _, err := world.AccessWorldObject(ctx, tb.WorldState, passKey, true, func(cursor *block.Cursor) error {
			body, err := forge_pass.UnmarshalPass(ctx, cursor)
			if err != nil {
				return err
			}
			body.PassState = forge_pass.State_PassState_COMPLETE
			body.Result = forge_value.NewResultWithSuccess()
			cursor.SetBlock(body, true)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Create the Worker and attach a log hook to verify batching and tracker skips.
	keypair, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, tb.WorldState, "worker/batch", "batch", []*identity.Keypair{keypair}, sender); err != nil {
		t.Fatal(err)
	}
	// logrus fires hooks only for enabled levels and the default testbed
	// logger is quiet (warn), so enable the info and debug lines the hook
	// observes.
	hook := &batchRetireLogHook{synced: make(chan struct{})}
	tb.Logger.Logger.SetLevel(logrus.DebugLevel)
	tb.Logger.Logger.AddHook(hook)

	// Start the Worker controller and wait for the 24 superseded Passes to detach.
	_, reference, err := worker_controller.StartControllerWithConfig(ctx, tb.Bus, worker_controller.NewConfig(tb.EngineID, "worker/batch", sender, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reference.Release)
	keypairKey := identity_world.NewKeypairKey(sender.String())
	want := []string{fmt.Sprintf("pass/batch/%02d", totalPasses), taskKey, "worker/batch"}
	for {
		var seqno uint64
		var assigned []string
		if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
			var err error
			seqno, err = ws.GetSeqno(ctx)
			if err != nil {
				return err
			}
			assigned, err = forge_world.ListKeypairObjects(ctx, ws, keypairKey)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if slices.Equal(assigned, want) {
			break
		}
		if _, err := tb.Engine.WaitSeqno(ctx, seqno+1); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-hook.synced:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// All 24 superseded Passes retired in one batch with zero trackers spawned.
	hook.mtx.Lock()
	batches, retired, started := hook.batches, hook.retired, slices.Clone(hook.startedTrackers)
	hook.mtx.Unlock()
	if batches != 1 || retired != totalPasses-1 {
		t.Fatalf("batch retirement logs = %d batches / %d retired, want 1 / %d", batches, retired, totalPasses-1)
	}
	for _, key := range started {
		if key != fmt.Sprintf("pass/batch/%02d", totalPasses) && strings.HasPrefix(key, "pass/batch/") {
			t.Fatalf("superseded Pass %q spawned an objectTracker instead of batch retiring", key)
		}
	}
}

type batchRetireLogHook struct {
	mtx             sync.Mutex
	batches         int
	retired         int
	startedTrackers []string
	syncedOnce      sync.Once
	synced          chan struct{}
}

func (*batchRetireLogHook) Levels() []logrus.Level { return logrus.AllLevels }

func (h *batchRetireLogHook) Fire(e *logrus.Entry) error {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	if e.Message == "worker batch-retired completed assignments" {
		h.batches++
		if n, ok := e.Data["retired"].(int); ok {
			h.retired += n
		}
	}
	if key, ok := strings.CutPrefix(e.Message, "starting object tracker: "); ok {
		h.startedTrackers = append(h.startedTrackers, key)
	}
	if strings.HasPrefix(e.Message, "worker assignments changed:") {
		h.syncedOnce.Do(func() { close(h.synced) })
	}
	return nil
}
