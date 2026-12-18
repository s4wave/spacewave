package forge_job_test

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
)

// TestForgeHelperRefusals pins that the Forge helpers an operation applies
// refuse what the operation and the World decide as a *world.OpRefusedError,
// and leave a failed read untyped.
func TestForgeHelperRefusals(t *testing.T) {
	// Start the Forge testbed.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws := tb.WorldState

	// A Job or Cluster the World does not hold is a refusal.
	if _, err := forge_job.LookupJobBody(ctx, ws, "jobs/missing"); !world.IsOpRefusedError(err) {
		t.Fatalf("missing job: %v, want a refusal", err)
	}
	if _, err := forge_cluster.LookupClusterBody(ctx, ws, "clusters/missing"); !world.IsOpRefusedError(err) {
		t.Fatalf("missing cluster: %v, want a refusal", err)
	}

	// A lookup that fails to read is not a refusal.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = forge_job.LookupJobBody(canceled, ws, "jobs/missing")
	if err == nil || world.IsOpRefusedError(err) {
		t.Fatalf("canceled lookup: %v, want an untyped error", err)
	}

	// A placement on a Worker the World does not hold is a refusal.
	placement := &forge_worker.Placement{WorkerObjectKey: "workers/missing", PeerId: "peer"}
	if err := placement.ValidateLinked(ctx, ws); !world.IsOpRefusedError(err) {
		t.Fatalf("placement on a missing worker: %v, want a refusal", err)
	}

	// A state the operation does not expect is a refusal for each Forge record.
	if err := forge_task.State_TaskState_PENDING.EnsureMatches(forge_task.State_TaskState_RUNNING); !world.IsOpRefusedError(err) {
		t.Fatalf("task state: %v, want a refusal", err)
	}
	if err := forge_pass.State_PassState_PENDING.EnsureMatches(forge_pass.State_PassState_RUNNING); !world.IsOpRefusedError(err) {
		t.Fatalf("pass state: %v, want a refusal", err)
	}
	if err := forge_execution.State_ExecutionState_PENDING.EnsureMatches(forge_execution.State_ExecutionState_RUNNING); !world.IsOpRefusedError(err) {
		t.Fatalf("execution state: %v, want a refusal", err)
	}

	// An empty object key is a refusal, as is a Task with an invalid name.
	if err := world_parent.SetObjectParent(ctx, ws, "", "parent", false); !world.IsOpRefusedError(err) {
		t.Fatalf("empty key: %v, want a refusal", err)
	}
	tasks := map[string]*forge_target.Target{"not a label!": {}}
	objState, _, err := forge_job.CreateJobWithTasks(ctx, ws, tb.Volume.GetPeerID(), "jobs/bad-task", tasks, "", nil, nil)
	world.ReleaseObjectState(objState)
	if !world.IsOpRefusedError(err) {
		t.Fatalf("invalid task name: %v, want a refusal", err)
	}
}
