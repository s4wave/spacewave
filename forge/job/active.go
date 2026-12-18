package forge_job

import (
	"context"

	"github.com/aperturerobotics/cayley/quad"
	"github.com/s4wave/spacewave/db/world"
	forge_task "github.com/s4wave/spacewave/forge/task"
)

const (
	// PredClusterToJob is the predicate linking a Cluster to a Job it holds.
	// The link is membership: it authorizes the Cluster's Job operations and
	// lasts the Job's lifetime.
	PredClusterToJob = quad.IRI("forge/cluster-job")
	// PredClusterToActiveJob links a Cluster to a Job that may have work: one
	// not COMPLETE, or one with a Task not COMPLETE. The Cluster runs a tracker
	// only for these Jobs, so its cost follows active Jobs, not every Job it
	// ever held.
	//
	// Every write that gives a Job work sets the link in the same write:
	// ClusterAssignJob, ClusterStartJob, LinkTask and a Task leaving COMPLETE
	// (ActivateTaskJobs). CompleteJob and Settle remove it after checking every
	// Task in their own write. forge/cluster/ActiveJob.tla checks that a Job
	// with work always has the link and that a finished Job loses it.
	PredClusterToActiveJob = quad.IRI("forge/cluster-active-job")
)

// activeClusterLimit bounds the Clusters one Job is looked up in. A Job
// normally belongs to one Cluster.
const activeClusterLimit uint32 = 64

// NewClusterToActiveJobQuad creates a quad marking a Job active in a Cluster.
func NewClusterToActiveJobQuad(clusterKey, jobKey string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(clusterKey, PredClusterToActiveJob.String(), jobKey, "")
}

// LinkTask links a Task into a Job and activates the Job in its Clusters, in
// the caller's write. Use it for every Job to Task link, so no Task joins a
// Job that no Cluster tracks.
func LinkTask(ctx context.Context, ws world.WorldState, jobKey, taskKey string) error {
	if err := ws.SetGraphQuad(ctx, NewJobToTaskQuad(jobKey, taskKey)); err != nil {
		return world.RefuseStateError(err)
	}
	return ActivateJob(ctx, ws, jobKey)
}

// ActivateJob marks the Job active in every Cluster holding it, in the
// caller's write. It reads one index entry per Cluster and writes only links
// that are missing, so repeating it changes nothing.
func ActivateJob(ctx context.Context, ws world.WorldState, jobKey string) error {
	clusters, err := world.CollectGraphPathStepWithKeys(ctx, ws, []string{jobKey}, world.GraphPathDirectionIn, PredClusterToJob.String(), activeClusterLimit)
	if err != nil {
		return err
	}
	for _, clusterKey := range clusters {
		if err := setActive(ctx, ws, clusterKey, jobKey); err != nil {
			return err
		}
	}
	return nil
}

// ActivateTaskJobs activates every Job linking the Task, in the caller's
// write. A Task leaving COMPLETE calls it, since its Job needs a tracker
// again to restart and complete.
func ActivateTaskJobs(ctx context.Context, ws world.WorldState, taskKey string) error {
	jobs, err := world.CollectGraphPathStepWithKeys(ctx, ws, []string{taskKey}, world.GraphPathDirectionIn, PredJobToTask.String(), activeClusterLimit)
	if err != nil {
		return err
	}
	for _, jobKey := range jobs {
		if err := ActivateJob(ctx, ws, jobKey); err != nil {
			return err
		}
	}
	return nil
}

// DeactivateJob removes the Job's active link from every Cluster, in the
// caller's write. The caller must have checked in the same write that every
// Task of the Job is COMPLETE.
func DeactivateJob(ctx context.Context, ws world.WorldState, jobKey string) error {
	clusters, err := world.CollectGraphPathStepWithKeys(ctx, ws, []string{jobKey}, world.GraphPathDirectionIn, PredClusterToActiveJob.String(), activeClusterLimit)
	if err != nil {
		return err
	}
	for _, clusterKey := range clusters {
		if err := ws.DeleteGraphQuad(ctx, NewClusterToActiveJobQuad(clusterKey, jobKey)); err != nil {
			return err
		}
	}
	return nil
}

// IsJobActive reports whether the Job is active in the Cluster.
func IsJobActive(ctx context.Context, ws world.WorldState, clusterKey, jobKey string) (bool, error) {
	links, err := ws.LookupGraphQuads(ctx, NewClusterToActiveJobQuad(clusterKey, jobKey), 1)
	if err != nil {
		return false, err
	}
	return len(links) != 0, nil
}

// setActive writes the active link unless it already exists.
func setActive(ctx context.Context, ws world.WorldState, clusterKey, jobKey string) error {
	active, err := IsJobActive(ctx, ws, clusterKey, jobKey)
	if err != nil || active {
		return err
	}
	return ws.SetGraphQuad(ctx, NewClusterToActiveJobQuad(clusterKey, jobKey))
}

// HasWork reports whether the Job needs a tracker: not canceled, and either
// not COMPLETE or holding a Task not COMPLETE. It reads the Job body, the Task
// index and Task bodies up to the first unfinished one.
func HasWork(ctx context.Context, ws world.WorldState, jobKey string) (bool, error) {
	// A canceled Job is settled; any other Job not COMPLETE has work.
	job, err := LookupJobBody(ctx, ws, jobKey)
	if err != nil {
		return false, err
	}
	if job.GetResult().GetCanceled() {
		return false, nil
	}
	if job.GetJobState() != State_JobState_COMPLETE {
		return true, nil
	}

	// A COMPLETE Job has work while any linked Task is unfinished.
	taskKeys, err := ListJobTasks(ctx, ws, jobKey)
	if err != nil {
		return false, err
	}
	for _, taskKey := range taskKeys {
		task, err := forge_task.LookupTaskBody(ctx, ws, taskKey)
		if err != nil {
			return false, err
		}
		if task.GetTaskState() != forge_task.State_TaskState_COMPLETE {
			return true, nil
		}
	}
	return false, nil
}
