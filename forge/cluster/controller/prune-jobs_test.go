package cluster_controller

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_allocation "github.com/s4wave/spacewave/forge/lib/git/allocation"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
)

// seededJob records the World keys created for one test Forge Job subtree.
type seededJob struct {
	jobKey    string
	taskKey   string
	targetKey string
	passKeys  []string
	execKeys  []string
}

// seedJobSpec configures a test Forge Job subtree.
type seedJobSpec struct {
	jobKey           string
	createdAt        time.Time
	taskAt           time.Time
	jobResult        *forge_value.Result
	taskResult       *forge_value.Result
	jobIncomplete    bool
	taskIncomplete   bool
	passIncomplete   bool
	execIncomplete   bool
	keepActive       bool
	watchInput       bool
	dirtyTarget      bool
	nilTaskTarget    bool
	passes           int
	snapshotOutputTo string
}

// seedClusterJob creates a Forge Job with Task, Target, Passes, and Executions
// on clusterKey and completes or leaves them in the requested state.
func seedClusterJob(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	peerID peer.ID,
	clusterKey string,
	spec seedJobSpec,
) seededJob {
	t.Helper()

	// Build the Task Target, optionally watching an input World object.
	target := &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}
	if spec.watchInput {
		target.Inputs = []*forge_target.Input{{
			Name:         "watched",
			InputType:    forge_target.InputType_InputType_WORLD_OBJECT,
			WatchChanges: true,
			WorldObject:  &forge_target.InputWorldObject{ObjectKey: "config/source"},
		}}
	}

	// Create the Job and assign it to the Cluster.
	createdTS := timestamp.New(spec.createdAt)
	jobObj, _, err := forge_job.CreateJobWithTasks(
		ctx, ws, peerID, spec.jobKey,
		map[string]*forge_target.Target{"run": target},
		peer.ID(""), nil, createdTS,
	)
	world.ReleaseObjectState(jobObj)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignJobToCluster(ctx, ws, clusterKey, spec.jobKey, peerID); err != nil {
		t.Fatal(err)
	}

	// Create the requested Passes and Executions under the Task.
	taskKey := forge_job.NewJobTaskKey(spec.jobKey, "run")
	targetKey := forge_task.NewTargetKey(taskKey)
	taskAt := spec.taskAt
	if taskAt.IsZero() {
		taskAt = spec.createdAt
	}
	taskTS := timestamp.New(taskAt)
	passCount := spec.passes
	if passCount <= 0 {
		passCount = 1
	}
	out := seededJob{
		jobKey:    spec.jobKey,
		taskKey:   taskKey,
		targetKey: targetKey,
	}
	for n := 1; n <= passCount; n++ {
		passKey := forge_task.NewPassKey(taskKey, uint64(n))
		passObj, _, err := forge_pass.CreatePassWithTarget(
			ctx, ws, peerID, passKey, forge_target.NewValueSet(), target,
			uint64(n), 1, peerID.String(), nil, taskTS,
		)
		if err != nil {
			world.ReleaseObjectState(passObj)
			t.Fatal(err)
		}
		if err := world_parent.SetObjectParent(ctx, ws, passKey, taskKey, false); err != nil {
			world.ReleaseObjectState(passObj)
			t.Fatal(err)
		}
		if err := ws.SetGraphQuad(ctx, forge_task.NewTaskToPassQuad(taskKey, passKey, uint64(n))); err != nil {
			world.ReleaseObjectState(passObj)
			t.Fatal(err)
		}

		// Create one Execution for this Pass.
		execKey := fmt.Sprintf("%s/execution/%s", passKey, peerID.String())
		_, _, err = world.AccessObjectState(ctx, passObj, false, func(bcs *block.Cursor) error {
			body, err := forge_pass.UnmarshalPass(ctx, bcs)
			if err != nil {
				return err
			}
			_, err = forge_pass.CreateExecutionWithPass(ctx, ws, peerID, execKey, passKey, bcs, body, peerID)
			return err
		})
		world.ReleaseObjectState(passObj)
		if err != nil {
			t.Fatal(err)
		}
		if err := world_parent.SetObjectParent(ctx, ws, execKey, passKey, false); err != nil {
			t.Fatal(err)
		}
		if err := ws.SetGraphQuad(ctx, forge_pass.NewPassToExecutionQuad(passKey, execKey)); err != nil {
			t.Fatal(err)
		}

		// Complete the Execution unless the spec asks for an incomplete one.
		if !spec.execIncomplete || n < passCount {
			if _, _, err := world.AccessWorldObject(ctx, ws, execKey, true, func(bcs *block.Cursor) error {
				execBody, err := forge_execution.UnmarshalExecution(ctx, bcs)
				if err != nil {
					return err
				}
				execBody.ExecutionState = forge_execution.State_ExecutionState_COMPLETE
				execBody.Result = forge_value.NewResultWithSuccess()
				bcs.SetBlock(execBody, true)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}

		// Complete the Pass unless the spec asks for an incomplete one.
		if !spec.passIncomplete || n < passCount {
			if _, _, err := world.AccessWorldObject(ctx, ws, passKey, true, func(bcs *block.Cursor) error {
				passBody, err := forge_pass.UnmarshalPass(ctx, bcs)
				if err != nil {
					return err
				}
				passBody.PassState = forge_pass.State_PassState_COMPLETE
				passBody.Result = forge_value.NewResultWithSuccess()
				bcs.SetBlock(passBody, true)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		out.passKeys = append(out.passKeys, passKey)
		out.execKeys = append(out.execKeys, execKey)
	}

	// Update the Task state, timestamp, embedded Target, and optional snapshot output.
	taskRes := spec.taskResult
	if taskRes == nil {
		taskRes = forge_value.NewResultWithSuccess()
	}
	if _, _, err := world.AccessWorldObject(ctx, ws, taskKey, true, func(bcs *block.Cursor) error {
		taskBody, err := forge_task.UnmarshalTask(ctx, bcs)
		if err != nil {
			return err
		}
		if !spec.nilTaskTarget {
			taskBody.SetTarget(bcs, target)
		}
		taskBody.PassNonce = uint64(passCount)
		taskBody.Timestamp = taskTS
		if spec.snapshotOutputTo != "" {
			taskBody.ValueSet = &forge_target.ValueSet{
				Outputs: []*forge_value.Value{
					forge_value.NewValueWithWorldObjectSnapshot("out", &forge_value.WorldObjectSnapshot{
						Key: spec.snapshotOutputTo,
					}),
				},
			}
		}
		if !spec.taskIncomplete {
			taskBody.TaskState = forge_task.State_TaskState_COMPLETE
			taskBody.Result = taskRes
		}
		bcs.SetBlock(taskBody, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Mutate the linked Target after Task completion when testing dirty Targets.
	if spec.dirtyTarget {
		dirty := &forge_target.Target{
			Exec: &forge_target.Exec{Disable: false},
		}
		if _, _, err := world.AccessWorldObject(ctx, ws, targetKey, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(dirty, true)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Complete the Job and deactivate it unless requested otherwise.
	if !spec.jobIncomplete {
		jobRes := spec.jobResult
		if jobRes == nil {
			jobRes = forge_value.NewResultWithSuccess()
		}
		if _, _, err := world.AccessWorldObject(ctx, ws, spec.jobKey, true, func(bcs *block.Cursor) error {
			jobBody, err := forge_job.UnmarshalJob(ctx, bcs)
			if err != nil {
				return err
			}
			jobBody.JobState = forge_job.State_JobState_COMPLETE
			jobBody.Result = jobRes
			bcs.SetBlock(jobBody, true)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !spec.keepActive {
			if err := forge_job.DeactivateJob(ctx, ws, spec.jobKey); err != nil {
				t.Fatal(err)
			}
		}
	}
	return out
}

// assertExists checks whether key exists in ws matches want.
func assertExists(t *testing.T, ctx context.Context, ws world.WorldState, key string, want bool) {
	t.Helper()
	got, err := ws.HasObject(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("HasObject(%q) = %v, want %v", key, got, want)
	}
}

// TestPruneCompletedJobsRetainsRecentAndFailed verifies oldest-first bounded
// pruning of completed Forge Jobs (with full Task/Target/Pass/Execution
// subtrees) while preserving the newest Retain tail, MinAge-recent Jobs,
// failed Jobs, and settled Jobs containing failed Tasks.
func TestPruneCompletedJobsRetainsRecentAndFailed(t *testing.T) {
	// Open a World testbed and create a Cluster.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws, peerID := tb.WorldState, tb.Volume.GetPeerID()
	clusterKey := "forge/clusters/primary"
	if _, _, err := forge_cluster.CreateCluster(ctx, ws, clusterKey, "primary", peerID, peerID); err != nil {
		t.Fatal(err)
	}

	// Seed old succeeded, old multi-pass, old failed, old settled-with-failed-task,
	// old-job-with-recent-task, and newest tail Jobs under forge/jobs/*.
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	old1 := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey:    "forge/jobs/01-old-ok",
		createdAt: now.Add(-72 * time.Hour),
		passes:    2,
	})
	old2 := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey:    "forge/jobs/02-old-settled-ok",
		createdAt: now.Add(-60 * time.Hour),
		jobResult: forge_value.NewResultWithCanceled(errors.New("Job settled")),
	})
	oldFailed := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey:     "forge/jobs/03-old-failed",
		createdAt:  now.Add(-50 * time.Hour),
		jobResult:  forge_value.NewResultWithError(errors.New("build failed")),
		taskResult: forge_value.NewResultWithError(errors.New("build failed")),
	})
	oldSettledFailedTask := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey:     "forge/jobs/04-old-settled-failed-task",
		createdAt:  now.Add(-48 * time.Hour),
		jobResult:  forge_value.NewResultWithCanceled(errors.New("Job settled")),
		taskResult: forge_value.NewResultWithError(errors.New("task boom")),
	})
	oldJobRecentTask := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey:    "forge/jobs/05-old-job-recent-task",
		createdAt: now.Add(-40 * time.Hour),
		taskAt:    now.Add(-2 * time.Hour),
	})
	recentTail := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey:    "forge/jobs/06-tail-new",
		createdAt: now.Add(-30 * time.Hour),
	})

	// DryRun reports the two eligible old Jobs without deleting anything.
	dry, err := PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
		Retain:     1,
		MinAge:     24 * time.Hour,
		Now:        now,
		ScanLimit:  2,
		BatchLimit: 1,
		DryRun:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dry.TotalJobs != 6 || dry.EligibleJobs != 2 || dry.PrunedJobs != 0 || dry.PrunedObjects != 0 ||
		dry.SkippedFailed != 2 || dry.SkippedRecent != 2 {
		t.Fatalf("unexpected dry-run result: %+v", dry)
	}
	assertExists(t, ctx, ws, old1.jobKey, true)

	// Real prune deletes only the two eligible old Job subtrees (including both
	// Passes and Executions of old1) and preserves failed, recent-task, and tail Jobs.
	res, err := PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
		Retain:     1,
		MinAge:     24 * time.Hour,
		Now:        now,
		ScanLimit:  2,
		BatchLimit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// old1 has 1 job + 1 task + 1 target + 2 passes + 2 execs = 7 objects.
	// old2 has 1 job + 1 task + 1 target + 1 pass + 1 exec = 5 objects.
	if res.PrunedJobs != 2 || res.PrunedObjects != 12 || res.SkippedFailed != 2 || res.SkippedRecent != 2 {
		t.Fatalf("unexpected prune result: %+v", res)
	}
	for _, gone := range append(
		append([]string{old1.jobKey, old1.taskKey, old1.targetKey}, old1.passKeys...),
		old1.execKeys...,
	) {
		assertExists(t, ctx, ws, gone, false)
	}
	for _, gone := range []string{old2.jobKey, old2.taskKey, old2.targetKey, old2.passKeys[0], old2.execKeys[0]} {
		assertExists(t, ctx, ws, gone, false)
	}
	for _, kept := range []string{oldFailed.jobKey, oldSettledFailedTask.jobKey, oldJobRecentTask.jobKey, recentTail.jobKey} {
		assertExists(t, ctx, ws, kept, true)
	}

	// Verify the Cluster's linked Jobs index no longer references pruned Jobs.
	linked, err := forge_cluster.ListClusterJobs(ctx, ws, clusterKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(linked) != 4 {
		t.Fatalf("remaining Cluster jobs = %v, want 4", linked)
	}
}

// TestPruneCompletedJobsAdversarialGuards verifies that every ownership,
// liveness, reactivity, Git allocation, external graph reference, snapshot
// preservation, and prefix filter guard refuses unsafe deletion.
func TestPruneCompletedJobsAdversarialGuards(t *testing.T) {
	// Open a World testbed and create two Clusters.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws, peerID := tb.WorldState, tb.Volume.GetPeerID()
	clusterKey := "forge/clusters/primary"
	otherCluster := "forge/clusters/secondary"
	for _, ck := range []string{clusterKey, otherCluster} {
		if _, _, err := forge_cluster.CreateCluster(ctx, ws, ck, "cluster", peerID, peerID); err != nil {
			t.Fatal(err)
		}
	}

	// Missing Cluster returns world.ErrObjectNotFound.
	if _, err := PruneCompletedJobs(ctx, tb.Engine, "forge/clusters/missing", PruneJobsOptions{}); !errors.Is(err, world.ErrObjectNotFound) {
		t.Fatalf("missing cluster err = %v, want ErrObjectNotFound", err)
	}

	// Seed every guarded Job shape plus one eligible Job with a WorldObjectSnapshot output.
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)

	activeJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-active", createdAt: old, keepActive: true,
	})
	incompletePassJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-pass-incomplete", createdAt: old, passIncomplete: true,
	})
	incompleteExecJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-exec-incomplete", createdAt: old, execIncomplete: true,
	})
	reactiveJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-reactive", createdAt: old, watchInput: true,
	})
	dirtyTargetJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-dirty-target", createdAt: old, dirtyTarget: true,
	})
	multiClusterJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-multi-cluster", createdAt: old,
	})
	if err := ws.SetGraphQuad(ctx, forge_cluster.NewClusterToJobQuad(otherCluster, multiClusterJob.jobKey)); err != nil {
		t.Fatal(err)
	}

	// FlowgraphRun-owned Job ("<runKey>/job" while "<runKey>" exists).
	fgRunKey := "flowgraph/reserve-maintenance/standing-run"
	obj, err := ws.CreateObject(ctx, fgRunKey, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	fgJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: fgRunKey + "/job", createdAt: old,
	})

	// Parent-owned Job (modeling a live GLaDOS LlmSession owning forge/jobs/<hash>).
	sessionKey := "glados/sessions/live-1/llm-session"
	obj, err = ws.CreateObject(ctx, sessionKey, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	sessionJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-session-owned", createdAt: old,
	})
	if err := world_parent.SetObjectParent(ctx, ws, sessionJob.jobKey, sessionKey, false); err != nil {
		t.Fatal(err)
	}
	if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(sessionJob.jobKey, "<glados/agent-turn-job-session>", sessionKey, "")); err != nil {
		t.Fatal(err)
	}

	// Cached-task external incoming reference pinning an otherwise eligible Job.
	cachedJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-cached-ref", createdAt: old,
	})
	extReaderKey := "forge/jobs/external-reader/task/run"
	obj, err = ws.CreateObject(ctx, extReaderKey, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := forge_task.LinkTaskCached(ctx, ws, extReaderKey, cachedJob.taskKey); err != nil {
		t.Fatal(err)
	}

	// Unreleased Git Allocation pins its Job; released Allocation is pruned with its Job.
	unreleasedAllocJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/guard-active-alloc", createdAt: old,
	})
	for _, k := range []string{"git/repo/1", "git/wt/1", "unixfs/wd/1"} {
		st, err := ws.CreateObject(ctx, k, nil)
		world.ReleaseObjectState(st)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := forge_allocation.CreateOrReuse(ctx, ws, forge_allocation.CreateArgs{
		JobObjectKey: unreleasedAllocJob.jobKey, PeerID: peerID.String(),
		RepoObjectKey: "git/repo/1", WorktreeObjectKey: "git/wt/1", WorkdirObjectKey: "unixfs/wd/1",
		BaseCommitHash: "1111111111111111111111111111111111111111", PathFamily: "ws",
	}); err != nil {
		t.Fatal(err)
	}

	releasedAllocJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/eligible-released-alloc", createdAt: old,
	})
	for _, k := range []string{"git/repo/2", "git/wt/2", "unixfs/wd/2"} {
		st, err := ws.CreateObject(ctx, k, nil)
		world.ReleaseObjectState(st)
		if err != nil {
			t.Fatal(err)
		}
	}
	_, releasedAllocKey, _, err := forge_allocation.CreateOrReuse(ctx, ws, forge_allocation.CreateArgs{
		JobObjectKey: releasedAllocJob.jobKey, PeerID: peerID.String(),
		RepoObjectKey: "git/repo/2", WorktreeObjectKey: "git/wt/2", WorkdirObjectKey: "unixfs/wd/2",
		BaseCommitHash: "2222222222222222222222222222222222222222", PathFamily: "ws",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := forge_allocation.ReleaseJobAllocations(ctx, ws, releasedAllocJob.jobKey); err != nil {
		t.Fatal(err)
	}

	// Eligible Job whose Task output names a WorldObjectSnapshot object that
	// must survive pruning, plus an eligible Job under another prefix.
	snapshotObjKey := "artifacts/keep-me"
	obj, err = ws.CreateObject(ctx, snapshotObjKey, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, ws, snapshotObjKey, "test/artifact"); err != nil {
		t.Fatal(err)
	}
	snapshotJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "forge/jobs/eligible-snapshot", createdAt: old, snapshotOutputTo: snapshotObjKey,
	})
	otherPrefixJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
		jobKey: "plugin-builds/eligible-other-prefix", createdAt: old,
	})

	// Prune only under prefix "forge/jobs/" with Retain=0 and MinAge=0.
	res, err := PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
		Retain:    0,
		MinAge:    0,
		Now:       now,
		KeyPrefix: "forge/jobs/",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrunedJobs != 2 {
		t.Fatalf("pruned jobs = %d, want 2 (result=%+v)", res.PrunedJobs, res)
	}
	assertExists(t, ctx, ws, releasedAllocJob.jobKey, false)
	assertExists(t, ctx, ws, releasedAllocKey, false)
	assertExists(t, ctx, ws, snapshotJob.jobKey, false)
	assertExists(t, ctx, ws, snapshotObjKey, true)
	assertExists(t, ctx, ws, otherPrefixJob.jobKey, true)

	// Confirm every guarded Job survived intact.
	for _, kept := range []string{
		activeJob.jobKey,
		incompletePassJob.jobKey,
		incompleteExecJob.jobKey,
		reactiveJob.jobKey,
		dirtyTargetJob.jobKey,
		multiClusterJob.jobKey,
		fgJob.jobKey,
		sessionJob.jobKey,
		cachedJob.jobKey,
		unreleasedAllocJob.jobKey,
	} {
		assertExists(t, ctx, ws, kept, true)
	}

	// Once the owning session is deleted, the orphaned session Job becomes eligible.
	if _, err := ws.DeleteObject(ctx, sessionKey); err != nil {
		t.Fatal(err)
	}
	res2, err := PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
		Retain:    0,
		MinAge:    0,
		Now:       now,
		KeyPrefix: "forge/jobs/",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res2.PrunedJobs != 1 {
		t.Fatalf("after session deletion pruned jobs = %d, want 1 (result=%+v)", res2.PrunedJobs, res2)
	}
	assertExists(t, ctx, ws, sessionJob.jobKey, false)

	// Verify FlowgraphRun Job stays protected even when pruning across all prefixes.
	res3, err := PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
		Retain: 0,
		MinAge: 0,
		Now:    now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res3.PrunedJobs != 1 {
		t.Fatalf("all-prefix prune jobs = %d, want 1 (otherPrefixJob) (result=%+v)", res3.PrunedJobs, res3)
	}
	assertExists(t, ctx, ws, otherPrefixJob.jobKey, false)
	assertExists(t, ctx, ws, fgJob.jobKey, true)
}

// TestPruneCompletedJobsRuntimeSwitch verifies that Controller background
// pruning stays completely disabled unless SPACEWAVE_FORGE_PRUNE_COMPLETED_JOBS
// is enabled, and prunes old completed Jobs off the request path once enabled.
func TestPruneCompletedJobsRuntimeSwitch(t *testing.T) {
	// Open a World testbed and create a Cluster.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws, peerID := tb.WorldState, tb.Volume.GetPeerID()
	clusterKey := "forge/clusters/switch-test"
	if _, _, err := forge_cluster.CreateCluster(ctx, ws, clusterKey, "switch-test", peerID, peerID); err != nil {
		t.Fatal(err)
	}

	// Seed DefaultPruneRetainJobs+2 old completed Jobs in one write transaction
	// so two exceed the default retention tail without slowing test setup.
	oldBase := time.Now().Add(-72 * time.Hour)
	total := DefaultPruneRetainJobs + 2
	jobKeys := make([]string, total)
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		for i := range total {
			key := fmt.Sprintf("forge/jobs/job-%04d", i)
			jobKeys[i] = key
			seedClusterJob(t, ctx, tx, peerID, clusterKey, seedJobSpec{
				jobKey:    key,
				createdAt: oldBase.Add(time.Duration(i) * time.Minute),
			})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// With the env unset, pruneCompletedJobs does zero work and keeps all Jobs.
	t.Setenv(PruneCompletedJobsEnv, "")
	ctrl := NewController(tb.Logger, tb.Bus, NewConfig(tb.EngineID, clusterKey, peerID))
	ctrl.pruneCompletedJobs(ctx, tb.Engine)
	assertExists(t, ctx, ws, jobKeys[0], true)
	assertExists(t, ctx, ws, jobKeys[1], true)

	// Enabling SPACEWAVE_FORGE_PRUNE_COMPLETED_JOBS prunes the two oldest Jobs
	// off the request path when Controller.Execute starts and stops cleanly on cancel.
	t.Setenv(PruneCompletedJobsEnv, "1")
	runCtx, runCancel := context.WithCancel(ctx)
	execDone := make(chan error, 1)
	go func() {
		execDone <- ctrl.Execute(runCtx)
	}()

	// Wait for the World revision advanced by background pruning, then verify
	// only the two oldest Jobs were deleted.
	deadline := time.Now().Add(5 * time.Second)
	for {
		exists, err := ws.HasObject(ctx, jobKeys[0])
		if err != nil {
			runCancel()
			t.Fatal(err)
		}
		if !exists {
			break
		}
		if time.Now().After(deadline) {
			runCancel()
			t.Fatalf("background prune did not delete %q before deadline", jobKeys[0])
		}
		seqno, err := tb.Engine.GetSeqno(ctx)
		if err != nil {
			runCancel()
			t.Fatal(err)
		}
		waitCtx, waitCancel := context.WithTimeout(ctx, 200*time.Millisecond)
		_, _ = tb.Engine.WaitSeqno(waitCtx, seqno+1)
		waitCancel()
	}
	runCancel()
	select {
	case <-execDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Controller.Execute did not exit after cancellation")
	}
	assertExists(t, ctx, ws, jobKeys[0], false)
	assertExists(t, ctx, ws, jobKeys[1], false)
	assertExists(t, ctx, ws, jobKeys[2], true)
	assertExists(t, ctx, ws, jobKeys[total-1], true)

	// Verify event-driven completion stride triggers pruneCh without polling.
	for range defaultPruneTriggerStride - 1 {
		ctrl.noteJobCompleted()
	}
	select {
	case <-ctrl.pruneCh:
		t.Fatal("pruneCh fired before reaching defaultPruneTriggerStride")
	default:
	}
	ctrl.noteJobCompleted()
	select {
	case <-ctrl.pruneCh:
	default:
		t.Fatal("pruneCh did not fire on defaultPruneTriggerStride completion")
	}
}

// writeHookEngine intercepts the first write transaction on Engine to inject
// a deterministic concurrent mutation between unlocked scan and write commit.
type writeHookEngine struct {
	world.Engine
	onFirstWrite func(ctx context.Context) error
	fired        bool
}

// NewTransaction invokes onFirstWrite once before opening the first write tx.
func (e *writeHookEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if write && !e.fired && e.onFirstWrite != nil {
		e.fired = true
		if err := e.onFirstWrite(ctx); err != nil {
			return nil, err
		}
	}
	return e.Engine.NewTransaction(ctx, write)
}

// releaseAllocForTest deletes an Allocation's checkout objects and marks it
// released so tests can exercise released Execution- and Pass-owned Allocations.
func releaseAllocForTest(t *testing.T, ctx context.Context, ws world.WorldState, allocKey string) {
	t.Helper()

	// Load the Allocation and remove its private checkout objects.
	alloc, err := forge_allocation.Lookup(ctx, ws, allocKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, checkoutKey := range []string{alloc.GetWorktreeObjectKey(), alloc.GetWorkdirObjectKey()} {
		if _, err := ws.DeleteObject(ctx, checkoutKey); err != nil {
			t.Fatal(err)
		}
	}

	// Mark the Allocation record as released.
	if _, _, err := world.AccessWorldObject(ctx, ws, allocKey, true, func(bcs *block.Cursor) error {
		body, err := forge_allocation.UnmarshalAllocation(ctx, bcs)
		if err != nil {
			return err
		}
		body.CleanupState = "released"
		bcs.SetBlock(body, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestPruneCompletedJobsAuditRegressions pins the four strict-lane deletion
// safety invariants: Pass/Execution Git Allocations, full Retain tail
// re-verification under the writer lock, fail-closed zero-activity MinAge,
// and nil/reactive embedded Task Target snapshot checks.
func TestPruneCompletedJobsAuditRegressions(t *testing.T) {
	// Open a World testbed and create a Cluster.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws, peerID := tb.WorldState, tb.Volume.GetPeerID()
	clusterKey := "forge/clusters/audit"
	if _, _, err := forge_cluster.CreateCluster(ctx, ws, clusterKey, "audit", peerID, peerID); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)

	// 1. Execution-owned and Pass-owned unreleased Git Allocations pin their
	// Jobs; once released with checkouts removed, both Job and Allocation prune.
	t.Run("pass_and_execution_git_allocations", func(t *testing.T) {
		// Seed a Job with an Execution-owned Allocation and another with a Pass-owned Allocation.
		execAllocJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
			jobKey: "forge/jobs/alloc-exec", createdAt: old,
		})
		passAllocJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
			jobKey: "forge/jobs/alloc-pass", createdAt: old,
		})
		for _, k := range []string{"git/repo/e", "git/wt/e", "unixfs/wd/e", "git/repo/p", "git/wt/p", "unixfs/wd/p"} {
			st, err := ws.CreateObject(ctx, k, nil)
			world.ReleaseObjectState(st)
			if err != nil {
				t.Fatal(err)
			}
		}
		_, execAllocKey, _, err := forge_allocation.CreateOrReuse(ctx, ws, forge_allocation.CreateArgs{
			ExecutionObjectKey: execAllocJob.execKeys[0], PeerID: peerID.String(),
			RepoObjectKey: "git/repo/e", WorktreeObjectKey: "git/wt/e", WorkdirObjectKey: "unixfs/wd/e",
			BaseCommitHash: "3333333333333333333333333333333333333333", BranchRef: "refs/heads/exec", PathFamily: "exec",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, passAllocKey, _, err := forge_allocation.CreateOrReuse(ctx, ws, forge_allocation.CreateArgs{
			ExecutionObjectKey: passAllocJob.execKeys[0], PassObjectKey: passAllocJob.passKeys[0], PeerID: peerID.String(),
			RepoObjectKey: "git/repo/p", WorktreeObjectKey: "git/wt/p", WorkdirObjectKey: "unixfs/wd/p",
			BaseCommitHash: "4444444444444444444444444444444444444444", BranchRef: "refs/heads/pass", PathFamily: "pass",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := ws.DeleteGraphQuad(ctx, world.NewGraphQuadWithKeys(
			passAllocJob.execKeys[0], forge_allocation.PredExecutionToAllocation.String(), passAllocKey, "",
		)); err != nil {
			t.Fatal(err)
		}

		// Both Jobs must be skipped while their Allocations remain active.
		res, err := PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
			Retain: 0, MinAge: 0, Now: now, KeyPrefix: "forge/jobs/alloc-",
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.PrunedJobs != 0 || res.SkippedUnsettled != 2 {
			t.Fatalf("unreleased pass/exec alloc prune = %+v, want 0 pruned and 2 unsettled", res)
		}
		assertExists(t, ctx, ws, execAllocJob.jobKey, true)
		assertExists(t, ctx, ws, passAllocJob.jobKey, true)

		// Once released and checkouts removed, both Jobs and Allocations prune cleanly.
		releaseAllocForTest(t, ctx, ws, execAllocKey)
		releaseAllocForTest(t, ctx, ws, passAllocKey)
		res, err = PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
			Retain: 0, MinAge: 0, Now: now, KeyPrefix: "forge/jobs/alloc-",
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.PrunedJobs != 2 {
			t.Fatalf("released pass/exec alloc prune = %+v, want 2 pruned", res)
		}
		for _, gone := range []string{execAllocJob.jobKey, execAllocKey, passAllocJob.jobKey, passAllocKey} {
			assertExists(t, ctx, ws, gone, false)
		}
	})

	// 2. Concurrent deletion of an interior Retain tail Job between scan and
	// write commit must abort the write batch under the writer lock.
	t.Run("interior_tail_toctou_aborts_write", func(t *testing.T) {
		// Seed 5 Jobs with Retain=3 so tailKeys=[j2, j3, j4] and candidates=[j0, j1].
		keys := make([]string, 5)
		for i := range 5 {
			keys[i] = fmt.Sprintf("forge/jobs/tail-%02d", i)
			seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
				jobKey: keys[i], createdAt: old.Add(time.Duration(i) * time.Minute),
			})
		}

		// Delete interior tail Job keys[3] right before the write transaction starts,
		// leaving boundary tail keys[2] and keys[4] intact.
		hooked := &writeHookEngine{
			Engine: tb.Engine,
			onFirstWrite: func(ctx context.Context) error {
				return world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
					_, err := tx.DeleteObject(ctx, keys[3])
					return err
				})
			},
		}
		res, err := PruneCompletedJobs(ctx, hooked, clusterKey, PruneJobsOptions{
			Retain: 3, MinAge: 0, Now: now, KeyPrefix: "forge/jobs/tail-",
		})
		if err != nil {
			t.Fatal(err)
		}
		if !hooked.fired {
			t.Fatal("write hook never ran")
		}
		if res.PrunedJobs != 0 {
			t.Fatalf("interior tail deletion still pruned %d jobs (res=%+v)", res.PrunedJobs, res)
		}
		assertExists(t, ctx, ws, keys[0], true)
		assertExists(t, ctx, ws, keys[1], true)

		// Unlinking an interior tail Job from the Cluster must also fail tailJobsRetained.
		if err := ws.DeleteGraphQuad(ctx, forge_cluster.NewClusterToJobQuad(clusterKey, keys[2])); err != nil {
			t.Fatal(err)
		}
		ok, err := tailJobsRetained(ctx, ws, clusterKey, []string{keys[0], keys[1], keys[2]}, 3)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Fatal("tailJobsRetained accepted a tail Job unlinked from clusterKey")
		}
	})

	// 3. MinAge > 0 fails closed when a Job subtree has only zero timestamps.
	t.Run("zero_activity_timestamp_fails_closed_for_min_age", func(t *testing.T) {
		// Seed a Job whose Job, Task, Pass, and Execution timestamps are Go's zero time.
		var zeroTime time.Time
		zeroJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
			jobKey: "forge/jobs/zero-ts", createdAt: zeroTime, taskAt: zeroTime,
		})
		res, err := PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
			Retain: 0, MinAge: 24 * time.Hour, Now: now, KeyPrefix: "forge/jobs/zero-ts",
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.PrunedJobs != 0 || res.SkippedRecent != 1 {
			t.Fatalf("zero-timestamp MinAge prune = %+v, want 0 pruned and 1 recent skip", res)
		}
		assertExists(t, ctx, ws, zeroJob.jobKey, true)
	})

	// 4. Nil embedded taskTarget fails closed as dirty against a non-nil linked
	// Target, and a watched input on the embedded taskTarget pins the Job.
	t.Run("nil_and_watched_embedded_task_target", func(t *testing.T) {
		// Seed a completed non-canceled Job whose Task has no embedded Target ref.
		nilTargetJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
			jobKey: "forge/jobs/target-nil", createdAt: old, nilTaskTarget: true,
		})

		// Seed a completed Job whose embedded Target has WatchChanges even after
		// its linked Target object is swapped to a non-watching Target.
		watchedEmbeddedJob := seedClusterJob(t, ctx, ws, peerID, clusterKey, seedJobSpec{
			jobKey: "forge/jobs/target-watched-embedded", createdAt: old, watchInput: true,
			taskResult: forge_value.NewResultWithCanceled(errors.New("canceled")),
			jobResult:  forge_value.NewResultWithCanceled(errors.New("canceled")),
		})
		plainTarget := &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}
		if _, _, err := world.AccessWorldObject(ctx, ws, watchedEmbeddedJob.targetKey, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(plainTarget, true)
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// Both Jobs must be skipped as unsettled.
		res, err := PruneCompletedJobs(ctx, tb.Engine, clusterKey, PruneJobsOptions{
			Retain: 0, MinAge: 0, Now: now, KeyPrefix: "forge/jobs/target-",
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.PrunedJobs != 0 || res.SkippedUnsettled != 2 {
			t.Fatalf("nil/watched embedded target prune = %+v, want 0 pruned and 2 unsettled", res)
		}
		assertExists(t, ctx, ws, nilTargetJob.jobKey, true)
		assertExists(t, ctx, ws, watchedEmbeddedJob.jobKey, true)
	})
}
