package worker_controller_test

import (
	"context"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	"github.com/s4wave/spacewave/identity"
)

// TestAutomaticExecutionWorkerToJob follows custody assigned by a real Worker,
// including Pass completion after an initially unplaced Execution is bound.
func TestAutomaticExecutionWorkerToJob(t *testing.T) {
	// Run an unplaced Job through the production Worker and Forge controllers.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	const jobKey = "job/automatic"
	result, err := tb.RunWorkerWithTasks(map[string]*forge_target.Target{
		"run": {Exec: &forge_target.Exec{Disable: true}},
	}, nil, 1, timestamp.Now(), jobKey, "cluster/automatic", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.GetResult().GetSuccess() {
		t.Fatalf("automatic Job result = %v", result.GetResult())
	}

	// Traverse the Worker's Execution, Pass, Task and Job through their real edges.
	query := &world.GraphPathQuery{
		StartKeys:   []string{"worker/1"},
		ResultLimit: 10,
		Steps: []world.GraphPathStep{
			{Direction: world.GraphPathDirectionIn, Predicate: forge_execution.PredExecutionToWorker.String(), Limit: 10},
			{Direction: world.GraphPathDirectionIn, Predicate: forge_pass.PredPassToExecution.String(), Limit: 10},
			{Direction: world.GraphPathDirectionIn, Predicate: forge_task.PredTaskToPass.String(), Limit: 10},
			{Direction: world.GraphPathDirectionIn, Predicate: forge_job.PredJobToTask.String(), Limit: 10},
		},
	}
	path, err := tb.WorldState.QueryGraphPath(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	if len(path.ObjectKeys) != 1 || path.ObjectKeys[0] != jobKey {
		t.Fatalf("Worker-to-Job path = %v, want %s", path, jobKey)
	}
}

// TestTrackerBindsExecutionWithoutIdleWrites binds an unplaced Execution once,
// then requires a tracker for the bound Execution to reconcile while another
// writer holds the World, and a Worker deciding from a stale unplaced snapshot
// to report no custody when another Worker bound the Execution first.
func TestTrackerBindsExecutionWithoutIdleWrites(t *testing.T) {
	// Link two eligible Workers to the Execution peer.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	peerID := tb.Volume.GetPeerID()
	publicKey, err := peerID.ExtractPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	keypair, err := identity.NewKeypair(publicKey, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctrls := map[string]*worker_controller.Controller{}
	for _, key := range []string{"worker/first", "worker/second"} {
		if _, _, err := forge_worker.CreateWorker(ctx, tb.WorldState, key, "worker", []*identity.Keypair{keypair}, peerID); err != nil {
			t.Fatal(err)
		}
		ctrls[key] = worker_controller.NewController(tb.Logger, tb.Bus, &worker_controller.Config{
			EngineId:  tb.EngineID,
			ObjectKey: key,
		})
	}
	const execKey = "execution/tracked"
	if _, err := forge_execution.CreateExecutionWithTarget(ctx, tb.WorldState, peerID, execKey,
		peerID, forge_target.NewValueSet(), &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}, nil, timestamp.Now()); err != nil {
		t.Fatal(err)
	}

	// Snapshot the unplaced Execution before the first Worker binds it.
	stale, err := tb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stale.Discard)
	processAt := func(ctx context.Context, worker string) string {
		t.Helper()
		snap, err := tb.Engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer snap.Discard()
		objType, err := ctrls[worker].ProcessObject(ctx, snap, execKey)
		if err != nil {
			t.Fatal(err)
		}
		return objType
	}
	if objType := processAt(ctx, "worker/first"); objType != forge_execution.ExecutionTypeID {
		t.Fatalf("first Worker binding object type = %q", objType)
	}

	// Hold the World writer: a bound Execution must reconcile from its snapshot.
	held, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	objType := processAt(waitCtx, "worker/first")
	cancel()
	held.Discard()
	if objType != forge_execution.ExecutionTypeID {
		t.Fatalf("bound Execution object type = %q", objType)
	}

	// The second Worker's stale snapshot shows no placement, but its write
	// transaction reads the first Worker's custody and must not claim it.
	objType, err = ctrls["worker/second"].ProcessObject(ctx, stale, execKey)
	if err != nil {
		t.Fatal(err)
	}
	if objType != "" {
		t.Fatalf("stale second Worker object type = %q", objType)
	}
	execution, object, err := forge_execution.LookupExecution(ctx, tb.WorldState, execKey)
	world.ReleaseObjectState(object)
	if err != nil {
		t.Fatal(err)
	}
	if got := execution.GetPlacement().GetWorkerObjectKey(); got != "worker/first" {
		t.Fatalf("Execution placement = %q, want worker/first", got)
	}
}

// TestTrackerSkipsCompletedControllers verifies that objectTracker releases
// child controller demand for completed Executions, Passes, and non-watching
// Tasks while retaining demand for completed Tasks whose Target watches inputs.
func TestTrackerSkipsCompletedControllers(t *testing.T) {
	// Run a completed one-shot Job so its Execution, Pass, and Task are complete.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	const jobKey = "job/completed-skip"
	result, err := tb.RunWorkerWithTasks(map[string]*forge_target.Target{
		"run": {Exec: &forge_target.Exec{Disable: true}},
	}, nil, 1, timestamp.Now(), jobKey, "cluster/completed-skip", nil)
	if err != nil || !result.GetResult().GetSuccess() {
		t.Fatalf("job run failed: result=%v err=%v", result, err)
	}
	ctrl := worker_controller.NewController(tb.Logger, tb.Bus, &worker_controller.Config{
		EngineId:  tb.EngineID,
		ObjectKey: "worker/1",
	})

	// Locate the completed Task, Pass, and Execution and verify ProcessObject
	// requests no child controller for any of them.
	_, taskKeys, err := forge_job.CollectJobTasks(ctx, tb.WorldState, jobKey)
	if err != nil || len(taskKeys) != 1 {
		t.Fatalf("CollectJobTasks: keys=%v err=%v", taskKeys, err)
	}
	passKeys, err := forge_task.ListTaskPasses(ctx, tb.WorldState, taskKeys[0])
	if err != nil || len(passKeys) != 1 {
		t.Fatalf("ListTaskPasses: keys=%v err=%v", passKeys, err)
	}
	execKeys, err := forge_pass.ListPassExecutions(ctx, tb.WorldState, passKeys[0])
	if err != nil || len(execKeys) != 1 {
		t.Fatalf("ListPassExecutions: keys=%v err=%v", execKeys, err)
	}
	for _, key := range []string{taskKeys[0], passKeys[0], execKeys[0]} {
		got, err := ctrl.ProcessObject(ctx, tb.WorldState, key)
		if err != nil {
			t.Fatalf("ProcessObject(%s): %v", key, err)
		}
		if got != "" {
			t.Fatalf("ProcessObject(%s) = %q, want empty for completed object", key, got)
		}
	}
}
