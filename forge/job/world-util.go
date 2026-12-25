package forge_job

import (
	"context"
	"maps"
	"slices"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

const jobGraphPathLimit uint32 = 1_000_000

// LookupJobBody looks up a Job body in the world.
func LookupJobBody(ctx context.Context, ws world.WorldState, objKey string) (*Job, error) {
	job, err := world.LookupObjectBody[Job](ctx, ws, objKey)
	return job, world.RefuseDecodeError(world.RefuseObjectNotFound(err))
}

// CheckJobType checks the type graph quad for a job.
func CheckJobType(ctx context.Context, ws world.WorldState, objKey string) error {
	return world_types.CheckObjectType(ctx, ws, objKey, JobTypeID)
}

// checkJobHasTask checks if the job is linked to a task.
func checkJobHasTask(ctx context.Context, w world.WorldState, jobKey, taskKey string) (bool, error) {
	gq, err := w.LookupGraphQuads(ctx, world.NewGraphQuad(
		world.KeyToGraphValue(jobKey).String(),
		PredJobToTask.String(),
		world.KeyToGraphValue(taskKey).String(),
		"",
	), 1)
	if err != nil {
		return false, err
	}
	return len(gq) != 0, nil
}

// EnsureJobHasTask checks if the job has the task and returns an error otherwise.
func EnsureJobHasTask(ctx context.Context, w world.WorldState, jobKey, taskKey string) error {
	hasTask, err := checkJobHasTask(ctx, w, jobKey, taskKey)
	if err == nil && !hasTask {
		err = world.NewOpRefusedError(errors.Errorf("job %s does not have task %s", jobKey, taskKey))
	}
	return err
}

// CreateJobWithTasks creates a pending Job object in the world.
//
// The tasks are created in name order.
// TasksPeer sets the peer ID to set on the tasks. Can be empty.
// Placement selects the Worker and authenticated Device peer for every Task.
func CreateJobWithTasks(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	objKey string,
	tasks map[string]*forge_target.Target,
	tasksPeer peer.ID,
	placement *forge_worker.Placement,
	ts *timestamp.Timestamp,
) (world.ObjectState, *bucket.ObjectRef, error) {
	// Validate the placement against the linked Worker and Device peer.
	if placement != nil {
		if err := placement.ValidateLinked(ctx, ws); err != nil {
			return nil, nil, errors.Wrap(err, "placement")
		}
	}

	// Create the pending Job record with the validated placement.
	njob := &Job{
		JobState:  State_JobState_PENDING,
		Placement: placement.CloneVT(),
		Timestamp: ts,
	}
	if err := njob.Validate(); err != nil {
		return nil, nil, world.NewOpRefusedError(err)
	}
	objState, rootRef, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
		bcs.ClearAllRefs()
		bcs.SetBlock(njob, true)
		return nil
	})
	if err != nil {
		world.ReleaseObjectState(objState)
		return nil, nil, world.RefuseStateError(err)
	}

	// create the <type> ref
	err = world_types.SetObjectType(ctx, ws, objKey, JobTypeID)
	if err != nil {
		return objState, rootRef, err
	}

	// Create the tasks, targets and links in name order. The order decides the
	// World's root, and an operation that creates a Job must store the same root
	// each time it is replayed.
	for _, taskName := range slices.Sorted(maps.Keys(tasks)) {
		// Create each named Task with its target and Job placement.
		taskTgt := tasks[taskName]
		if err := forge_task.ValidateName(taskName); err != nil {
			world.ReleaseObjectState(objState)
			return nil, nil, world.NewOpRefusedError(errors.Wrapf(err, "tasks[%s]", taskName))
		}
		taskKey := NewJobTaskKey(objKey, taskName)
		replicas := uint32(1)
		var createdObject world.ObjectState
		createdObject, _, err = forge_task.CreateTaskWithTarget(ctx, ws, sender, taskKey, taskName, taskTgt, tasksPeer, replicas, placement, ts)
		world.ReleaseObjectState(createdObject)
		if err != nil {
			return objState, rootRef, errors.Wrapf(err, "tasks[%s]", taskName)
		}

		// create the parent link
		err = world_parent.SetObjectParent(ctx, ws, taskKey, objKey, false)
		if err != nil {
			return objState, rootRef, err
		}

		// Link the Task into the Job.
		if err := LinkTask(ctx, ws, objKey, taskKey); err != nil {
			return objState, rootRef, err
		}
	}

	return objState, rootRef, nil
}

// WaitJobComplete waits until the Job is in the COMPLETE state.
func WaitJobComplete(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	jobObjectKey string,
) (*Job, error) {
	// wait for Job to complete
	var finalState *Job
	var lastState State
	loop := world_control.NewWatchLoop(
		le,
		jobObjectKey,
		world_control.NewWaitForStateHandler(
			func(ctx context.Context, ws world.WorldState, obj world.ObjectState, rootCs *block.Cursor, rev uint64) (bool, error) {
				// Keep watching until the Job object is available.
				if obj == nil {
					return true, nil
				}

				// Decode the current Job record from its root cursor.
				job, err := UnmarshalJob(ctx, rootCs)
				if err != nil {
					return true, err
				}

				// Report Job state transitions and their failure details.
				nextState := job.GetJobState()
				if nextState != lastState {
					lastState = nextState
					le.Debugf("job is in state: %s", nextState.String())
					result := job.GetResult()
					if ferr := result.GetFailError(); ferr != "" && !result.GetCanceled() {
						le.WithError(errors.New(ferr)).Warn("job failed")
					}
				}

				// Retain the completed Job record and stop its watch.
				complete := job.IsComplete()
				if complete {
					finalState = job
				}
				return !complete, nil
			},
		),
	)
	if err := loop.Execute(ctx, ws); err != nil {
		return nil, err
	}
	return finalState, nil
}

// ListJobTasks lists all Execution object keys that are linked to by the Job.
func ListJobTasks(ctx context.Context, w world.WorldState, jobKeys ...string) ([]string, error) {
	return world.CollectGraphPathStepWithKeys(
		ctx,
		w,
		jobKeys,
		world.GraphPathDirectionOut,
		PredJobToTask.String(),
		jobGraphPathLimit,
	)
}

// CollectJobTasks collects all Tasks linked to by the Job.
// If any of the linked tasks are invalid, returns an error.
func CollectJobTasks(
	ctx context.Context,
	ws world.WorldState,
	jobObjectKeys ...string,
) ([]*forge_task.Task, []string, error) {
	// Collect the Task keys linked to the requested Jobs.
	kpObjectKeys, err := ListJobTasks(ctx, ws, jobObjectKeys...)
	if err != nil {
		return nil, nil, err
	}

	// Load the linked Task bodies and reject missing objects.
	bodies, err := world.LookupObjectBodies[forge_task.Task](ctx, ws, kpObjectKeys)
	if err != nil {
		return nil, nil, err
	}
	tasks := make([]*forge_task.Task, len(bodies))
	for i, body := range bodies {
		if !body.Exists {
			return nil, nil, world.NewOpRefusedError(world.ErrObjectNotFound)
		}
		if body.MissingRoot != nil {
			return nil, nil, block.NotFoundError(body.MissingRoot)
		}
		tasks[i] = body.Body
	}

	return tasks, kpObjectKeys, nil
}
