package worker_controller_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_tx "github.com/s4wave/spacewave/forge/task/tx"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// ownerWorkerKey is the Worker of the owner tests.
const ownerWorkerKey = "worker/owner"

// ownerHandler runs a test function as a target.
type ownerHandler func(ctx context.Context) error

// Execute runs the function.
func (h ownerHandler) Execute(ctx context.Context) error { return h(ctx) }

// startOwnerWorker starts a Worker for the testbed's peer. handlers holds the
// target functions by config id.
func startOwnerWorker(t *testing.T, ctx context.Context, handlers map[string]func(context.Context, forge_target.ExecControllerHandle) error) (*testbed.Testbed, peer.ID) {
	// Register the World operations and the targets.
	t.Helper()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	releaseOps, err := tb.Bus.AddController(ctx, world.NewLookupOpController("owner-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOps)
	registry := space_exec.NewRegistry()
	for id, run := range handlers {
		registry.Register(id, func(_ context.Context, _ *logrus.Entry, _ world.WorldState, handle forge_target.ExecControllerHandle, _ forge_target.InputMap, _ []byte) (space_exec.Handler, error) {
			return ownerHandler(func(ctx context.Context) error { return run(ctx, handle) }), nil
		})
	}
	for _, factory := range space_exec.BridgeFactories(registry) {
		tb.StaticResolver.AddFactory(factory)
	}

	// Create and run the Worker of the testbed's peer.
	sender := tb.Volume.GetPeerID()
	publicKey, err := sender.ExtractPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	keypair, err := identity.NewKeypair(publicKey, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, tb.WorldState, ownerWorkerKey, "owner", []*identity.Keypair{keypair}, sender); err != nil {
		t.Fatal(err)
	}
	_, ref, err := worker_controller.StartControllerWithConfig(ctx, tb.Bus, worker_controller.NewConfig(tb.EngineID, ownerWorkerKey, sender, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	return tb, sender
}

// ownerTarget returns a target that runs the function registered as id.
func ownerTarget(id string) *forge_target.Target {
	return &forge_target.Target{Exec: &forge_target.Exec{Controller: &configset_proto.ControllerConfig{Id: id, Rev: 1}}}
}

// TestWorkerRunsReassignedJobOnce takes the Worker's right to run a Job away
// while its target runs, gives it back while that target still drains, and
// requires one live target at any time, one Execution and one result. A Job of
// another Worker completes meanwhile.
func TestWorkerRunsReassignedJobOnce(t *testing.T) {
	// Hold the first run after its cancellation until the test lets it drain.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var runs, live atomic.Int32
	started, canceled, drain := make(chan struct{}, 2), make(chan struct{}), make(chan struct{})
	tb, sender := startOwnerWorker(t, ctx, map[string]func(context.Context, forge_target.ExecControllerHandle) error{
		"test/owner": func(ctx context.Context, _ forge_target.ExecControllerHandle) error {
			if live.Add(1) != 1 {
				t.Error("two targets of one Execution run at once")
			}
			defer live.Add(-1)
			first := runs.Add(1) == 1
			started <- struct{}{}
			if !first {
				return nil
			}
			<-ctx.Done()
			close(canceled)
			<-drain
			return ctx.Err()
		},
	})

	// Assign a Job to the Worker and wait until its target runs.
	const jobKey, clusterKey = "job/owner", "cluster/owner"
	if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, clusterKey, "owner", sender, sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, tb.WorldState, clusterKey, ownerWorkerKey, sender); err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		job, _, err := forge_job.CreateJobWithTasks(ctx, ws, sender, jobKey, map[string]*forge_target.Target{"run": ownerTarget("test/owner")}, "", nil, timestamp.Now())
		world.ReleaseObjectState(job)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignJobToCluster(ctx, tb.WorldState, clusterKey, jobKey, sender); err != nil {
		t.Fatal(err)
	}
	<-started

	// Unlink the peer from the Worker, which cancels the run.
	eligible := identity_world.NewObjectToKeypairQuad(ownerWorkerKey, identity_world.NewKeypairKey(sender.String()))
	if err := tb.WorldState.DeleteGraphQuad(ctx, eligible); err != nil {
		t.Fatal(err)
	}
	<-canceled

	// Complete a Job of another Worker meanwhile.
	if _, err := tb.RunWorkerWithTasks(map[string]*forge_target.Target{
		"run": {Exec: &forge_target.Exec{Disable: true}},
	}, nil, 1, timestamp.Now(), "job/unrelated", "cluster/unrelated", nil); err != nil {
		t.Fatal(err)
	}

	// Link the peer again, and require the next run to wait for the first.
	if err := tb.WorldState.SetGraphQuad(ctx, eligible); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
		t.Error("the second run did not wait for the first to drain")
	case <-time.After(500 * time.Millisecond):
	}
	close(drain)

	// Require the Job to complete after exactly one more run.
	job, err := forge_job.WaitJobComplete(ctx, tb.Logger, tb.WorldState, jobKey)
	if err != nil {
		t.Fatal(err)
	}
	if !job.GetResult().GetSuccess() || runs.Load() != 2 {
		t.Fatalf("Job result = %v after %d runs, want success after 2", job.GetResult(), runs.Load())
	}

	// Require one Pass with one Execution, settled under its first claim.
	taskKey := forge_job.NewJobTaskKey(jobKey, "run")
	passes, err := forge_task.ListTaskPasses(ctx, tb.WorldState, taskKey)
	if err != nil || len(passes) != 1 {
		t.Fatalf("Passes = %v, %v, want one", passes, err)
	}
	executions, _, err := forge_pass.CollectPassExecutions(ctx, tb.WorldState, passes[0])
	if err != nil || len(executions) != 1 {
		t.Fatalf("Executions = %v, %v, want one", executions, err)
	}
	if got := executions[0]; got.GetExecutionState() != forge_execution.State_ExecutionState_COMPLETE || got.GetClaim().GetEpoch() != 1 {
		t.Fatalf("Execution = %v, want complete at epoch 1", got)
	}
}

// TestCachedOutputSurvivesFailedConsumer completes a Task with the outputs of
// an earlier one, fails and retries the Task that consumes them, and removes
// the earlier Task. It requires the source target to run only once, and a late
// completion from the cache to leave a Task that already started alone.
func TestCachedOutputSurvivesFailedConsumer(t *testing.T) {
	// Run a source with a reusable output and a consumer that fails once.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var sourceRuns, consumerRuns atomic.Int32
	hold := make(chan struct{})
	tb, sender := startOwnerWorker(t, ctx, map[string]func(context.Context, forge_target.ExecControllerHandle) error{
		"test/source": func(ctx context.Context, handle forge_target.ExecControllerHandle) error {
			sourceRuns.Add(1)
			return handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
				ref, _, err := cs.PutBlock(ctx, []byte("built once"), nil)
				if err != nil {
					return err
				}
				return handle.SetOutputs(ctx, forge_value.ValueSlice{forge_value.NewValueWithBlockRef("out", ref)}, true)
			})
		},
		"test/consumer": func(context.Context, forge_target.ExecControllerHandle) error {
			if consumerRuns.Add(1) == 1 {
				return errors.New("consumer failed")
			}
			return nil
		},
		"test/hold": func(ctx context.Context, _ forge_target.ExecControllerHandle) error {
			select {
			case <-hold:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})

	// Describe the source, its consumer and a Task that keeps running.
	source := ownerTarget("test/source")
	source.Exec.ReuseOutputs = true
	source.Outputs = []*forge_target.Output{{Name: "out", OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: "out"}}
	consumer := ownerTarget("test/consumer")
	consumer.Inputs = []*forge_target.Input{{
		Name:       "in",
		InputType:  forge_target.InputType_InputType_TASK_OUTPUT,
		TaskOutput: &forge_target.InputTaskOutput{TaskKey: "task/cached", OutputName: "out"},
	}}
	held := ownerTarget("test/hold")
	held.Exec.ReuseOutputs = true
	create := func(key string, target *forge_target.Target) {
		t.Helper()
		obj, _, err := forge_task.CreateTaskWithTarget(ctx, tb.WorldState, sender, key, "owner", target, sender, 1, nil, timestamp.Now())
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	wait := func(key string, state forge_task.State) *forge_task.Task {
		t.Helper()
		var task *forge_task.Task
		waitWorld(ctx, t, tb, func() bool {
			var err error
			task, err = forge_task.LookupTaskBody(ctx, tb.WorldState, key)
			if err != nil {
				t.Fatal(err)
			}
			return task.GetTaskState() == state
		})
		return task
	}

	// Build the output once, then complete another Task with it.
	create("task/source", source)
	built := wait("task/source", forge_task.State_TaskState_COMPLETE)
	create("task/cached", source)
	cached := wait("task/cached", forge_task.State_TaskState_COMPLETE)
	if !cached.GetResult().GetSuccess() || cached.GetPassNonce() != 0 || !cached.GetValueSet().EqualVT(built.GetValueSet()) {
		t.Fatalf("cached Task = %v, want the outputs of %v without a Pass", cached, built)
	}

	// Fail the consumer, and require the cached Task to stay as it was.
	create("task/consumer", consumer)
	if got := wait("task/consumer", forge_task.State_TaskState_COMPLETE); got.GetResult().GetSuccess() {
		t.Fatal("the consumer did not fail")
	}
	if got := wait("task/cached", forge_task.State_TaskState_COMPLETE); !got.EqualVT(cached) {
		t.Fatalf("the failed consumer changed the cached Task to %v", got)
	}

	// Retry the consumer with its input after the source is gone.
	if _, err := tb.WorldState.DeleteObject(ctx, "task/source"); err != nil {
		t.Fatal(err)
	}
	retry := forge_target.NewValueSet()
	retry.Inputs = []*forge_value.Value{forge_value.NewValueWithBlockRef("in", cached.GetValueSet().GetOutputs()[0].GetBlockRef())}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, task_tx.NewTxRetry("task/consumer", 1, retry), sender); err != nil {
		t.Fatal(err)
	}
	if got := wait("task/consumer", forge_task.State_TaskState_COMPLETE); !got.GetResult().GetSuccess() || got.GetPassNonce() != 2 {
		t.Fatalf("retried consumer = %v, want success of its second Pass", got)
	}

	// Complete a third Task from the cached one.
	create("task/third", source)
	if got := wait("task/third", forge_task.State_TaskState_COMPLETE); !got.GetValueSet().EqualVT(built.GetValueSet()) {
		t.Fatalf("third Task = %v, want the outputs of %v", got, built)
	}
	if got := sourceRuns.Load(); got != 1 {
		t.Fatalf("source runs = %d, want 1", got)
	}

	// Deliver a completion from the cache to a Task that already started.
	create("task/held", held)
	running := wait("task/held", forge_task.State_TaskState_RUNNING)
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, task_tx.NewTxCompleteCached("task/held", "task/cached"), sender); !world.IsOpRefusedError(err) {
		t.Fatalf("late completion from the cache = %v, want a refusal", err)
	}
	if got := wait("task/held", forge_task.State_TaskState_RUNNING); got.GetPassNonce() != running.GetPassNonce() {
		t.Fatalf("running Task moved from Pass %d to %d", running.GetPassNonce(), got.GetPassNonce())
	}
	close(hold)
	wait("task/held", forge_task.State_TaskState_COMPLETE)
}
