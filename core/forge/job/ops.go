package forge_job_ops

import (
	"context"

	"github.com/pkg/errors"
	space_exec_noop "github.com/s4wave/spacewave/core/forge/exec/noop"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// Validate cursorily validates the operation.
func (o *ForgeJobCreateOp) Validate() error {
	// Validate the requested placement before creating the job.
	if placement := o.GetPlacement(); placement.SizeVT() != 0 {
		if err := placement.Validate(); err != nil {
			return errors.Wrap(err, "placement")
		}
	}

	// Require the job and cluster keys for assignment.
	if o.GetJobKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "job_key")
	}
	if o.GetClusterKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "cluster_key")
	}

	// Require task definitions with valid and distinct Forge task names.
	if len(o.GetTaskDefs()) == 0 {
		return errors.New("at least one task definition is required")
	}
	seen := make(map[string]struct{}, len(o.GetTaskDefs()))
	for i, td := range o.GetTaskDefs() {
		name := td.GetName()
		if err := forge_task.ValidateName(name); err != nil {
			return errors.Wrapf(err, "task_defs[%d]", i)
		}
		if _, ok := seen[name]; ok {
			return errors.Errorf("task_defs[%d]: duplicate task name %q", i, name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// ApplyWorldOp applies the operation as a world operation.
func (o *ForgeJobCreateOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Read the cluster and job keys targeted by this operation.
	clusterKey := o.GetClusterKey()
	jobKey := o.GetJobKey()

	// Check the cluster exists and can be decoded as a Cluster object.
	cluster, err := forge_cluster.LookupClusterBody(ctx, ws, clusterKey)
	if err != nil {
		return false, errors.Wrap(err, "cluster")
	}
	if err := cluster.Validate(); err != nil {
		return false, errors.Wrap(err, "cluster")
	}

	// Build the tasks map from the task definitions.
	tasks := make(map[string]*forge_target.Target, len(o.GetTaskDefs()))
	for _, td := range o.GetTaskDefs() {
		tasks[td.GetName()] = space_exec_noop.NewTarget()
	}

	// Create the job with tasks.
	var createdObject world.ObjectState
	createdObject, _, err = forge_job.CreateJobWithTasks(ctx, ws, sender, jobKey, tasks, "", o.GetPlacement(), o.GetTimestamp())
	world.ReleaseObjectState(createdObject)
	if err != nil {
		return false, err
	}

	// Assign the job to the cluster.
	assignOp := forge_cluster.NewClusterAssignJobOp(clusterKey, jobKey)
	_, _, err = ws.ApplyWorldOp(ctx, assignOp, sender)
	if err != nil {
		return false, err
	}

	return false, nil
}

// _ is a type assertion
var _ world.Operation = (*ForgeJobCreateOp)(nil)
