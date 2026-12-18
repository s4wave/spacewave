package cluster_controller

import (
	"context"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
)

// TestActiveJobLinkLifecycle pins the active link contract checked by
// forge/cluster/ActiveJob.tla: assignment activates a Job, completion
// deactivates it, a new Task or a Task leaving COMPLETE activates it again,
// and the startup backfill activates a Job with work that lost its link.
func TestActiveJobLinkLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)

	// Open a World testbed with a Cluster.
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws, peerID := tb.WorldState, tb.Volume.GetPeerID()
	clusterKey, jobKey := "test-cluster", "test-job"
	if _, _, err := forge_cluster.CreateCluster(ctx, ws, clusterKey, "test-cluster", peerID, peerID); err != nil {
		t.Fatal(err)
	}

	// expectActive checks the active link and the controller's sync list.
	expectActive := func(what string, want bool) {
		t.Helper()
		got, err := forge_job.IsJobActive(ctx, ws, clusterKey, jobKey)
		if err != nil {
			t.Fatal(err)
		}
		listed, err := forge_cluster.ListClusterActiveJobs(ctx, ws, clusterKey)
		if err != nil {
			t.Fatal(err)
		}
		if got != want || (len(listed) == 1) != want {
			t.Fatalf("%s: active %v listed %v, want active %v", what, got, listed, want)
		}
	}
	// completeTask marks a Task COMPLETE with a result.
	completeTask := func(key string, res *forge_value.Result) {
		t.Helper()
		target, err := forge_target.LookupTarget(ctx, ws, forge_task.NewTargetKey(key))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
			task, err := forge_task.UnmarshalTask(ctx, bcs)
			if err != nil {
				return err
			}
			task.SetTarget(bcs, target)
			task.TaskState = forge_task.State_TaskState_COMPLETE
			task.Result = res
			bcs.SetBlock(task, true)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	completeJob := func() {
		t.Helper()
		if _, _, err := forge_cluster.CompleteJob(ctx, ws, clusterKey, jobKey, peerID); err != nil {
			t.Fatal(err)
		}
	}

	// Assignment activates the Job.
	targets := map[string]*forge_target.Target{"a": {Exec: &forge_target.Exec{Disable: true}}}
	obj, _, err := forge_job.CreateJobWithTasks(ctx, ws, peerID, jobKey, targets, peer.ID(""), nil, timestamp.Now())
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	expectActive("created", false)
	if _, _, err := forge_cluster.AssignJobToCluster(ctx, ws, clusterKey, jobKey, peerID); err != nil {
		t.Fatal(err)
	}
	expectActive("assigned", true)

	// Completing every Task and the Job deactivates it.
	taskA := forge_job.NewJobTaskKey(jobKey, "a")
	completeTask(taskA, forge_value.NewResultWithSuccess())
	completeJob()
	expectActive("completed", false)

	// Linking a new Task reactivates the completed Job, and completion with
	// the new Task still pending keeps it active.
	taskB := forge_job.NewJobTaskKey(jobKey, "b")
	obj, _, err = forge_task.CreateTaskWithTarget(ctx, ws, peerID, taskB, "b", &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}, peer.ID(""), 1, nil, timestamp.Now())
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := forge_job.LinkTask(ctx, ws, jobKey, taskB); err != nil {
		t.Fatal(err)
	}
	expectActive("linked task", true)
	completeJob()
	expectActive("complete with pending task", true)
	completeTask(taskB, forge_value.NewResultWithSuccess())
	completeJob()
	expectActive("second completion", false)

	// A Task leaving COMPLETE reactivates its Job.
	if err := forge_job.ActivateTaskJobs(ctx, ws, taskB); err != nil {
		t.Fatal(err)
	}
	expectActive("task restart", true)
	completeJob()
	expectActive("restart completed", false)

	// The backfill activates a Job with work that lost its link, and leaves
	// a finished Job inactive.
	controller := NewController(tb.Logger, tb.Bus, NewConfig(tb.EngineID, clusterKey, peerID))
	controller.backfillActiveJobs(ctx, tb.Engine)
	expectActive("backfill of finished job", false)
	if _, _, err := world.AccessWorldObject(ctx, ws, taskB, true, func(bcs *block.Cursor) error {
		task, err := forge_task.UnmarshalTask(ctx, bcs)
		if err != nil {
			return err
		}
		task.TaskState = forge_task.State_TaskState_PENDING
		task.Result = nil
		bcs.SetBlock(task, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	expectActive("unlinked pending task", false)
	controller.backfillActiveJobs(ctx, tb.Engine)
	expectActive("backfill of job with work", true)
}
