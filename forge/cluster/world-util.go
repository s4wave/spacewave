package forge_cluster

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
)

const clusterGraphPathLimit uint32 = 1_000_000

// LookupCluster looks up a cluster in the world.
func LookupCluster(ctx context.Context, ws world.WorldState, objKey string) (*Cluster, world.ObjectState, error) {
	return world.LookupObject[Cluster](ctx, ws, objKey)
}

// LookupClusterBody looks up a Cluster body in the world.
func LookupClusterBody(ctx context.Context, ws world.WorldState, objKey string) (*Cluster, error) {
	cluster, err := world.LookupObjectBody[Cluster](ctx, ws, objKey)
	return cluster, world.RefuseDecodeError(world.RefuseObjectNotFound(err))
}

// CheckClusterType checks the type graph quad for a cluster.
func CheckClusterType(ctx context.Context, ws world.WorldState, objKey string) error {
	return world_types.CheckObjectType(ctx, ws, objKey, ClusterTypeID)
}

// ListClusterJobs lists all Job object keys that are linked to by the Cluster.
func ListClusterJobs(ctx context.Context, w world.WorldState, clusterKeys ...string) ([]string, error) {
	return world.CollectGraphPathStepWithKeys(
		ctx,
		w,
		clusterKeys,
		world.GraphPathDirectionOut,
		PredClusterToJob.String(),
		clusterGraphPathLimit,
	)
}

// ListClusterActiveJobs lists the Jobs that may have work in the Cluster, the
// ones its controller tracks.
func ListClusterActiveJobs(ctx context.Context, w world.WorldState, clusterKey string) ([]string, error) {
	return world.CollectGraphPathStepWithKeys(
		ctx,
		w,
		[]string{clusterKey},
		world.GraphPathDirectionOut,
		PredClusterToActiveJob.String(),
		clusterGraphPathLimit,
	)
}

// CollectClusterJobs collects all active Job linked to by the Cluster.
// If any of the linked states are invalid, returns an error.
func CollectClusterJobs(
	ctx context.Context,
	ws world.WorldState,
	clusterKeys ...string,
) ([]*forge_job.Job, []string, error) {

	// List the job keys linked to the clusters.
	kpObjectKeys, err := ListClusterJobs(ctx, ws, clusterKeys...)
	if err != nil {
		return nil, nil, err
	}

	// Load and validate each linked job body.
	states := make([]*forge_job.Job, len(kpObjectKeys))
	for i, objKey := range kpObjectKeys {
		states[i], err = forge_job.LookupJobBody(ctx, ws, objKey)
		if err == nil {
			err = states[i].Validate()
		}
		if err != nil {
			return nil, nil, errors.Wrapf(err, "jobs[%s]", objKey)
		}
	}

	return states, kpObjectKeys, nil
}

// CheckClusterHasJob checks if the cluster is linked to a job.
func CheckClusterHasJob(ctx context.Context, w world.WorldState, clusterKey, jobKey string) (bool, error) {
	gq, err := w.LookupGraphQuads(ctx, world.NewGraphQuad(
		world.KeyToGraphValue(clusterKey).String(),
		PredClusterToJob.String(),
		world.KeyToGraphValue(jobKey).String(),
		"",
	), 1)
	if err != nil {
		return false, err
	}
	return len(gq) != 0, nil
}

// EnsureClusterHasJob checks if the cluster has the job and returns an error otherwise.
func EnsureClusterHasJob(ctx context.Context, w world.WorldState, clusterKey, jobKey string) error {
	hasJob, err := CheckClusterHasJob(ctx, w, clusterKey, jobKey)
	if err == nil && !hasJob {
		err = world.NewOpRefusedError(errors.Errorf("cluster %s does not have job %s", clusterKey, jobKey))
	}
	return err
}

// ListClusterWorkers lists all Worker object keys that are linked to by the Cluster.
func ListClusterWorkers(ctx context.Context, w world.WorldState, clusterKeys ...string) ([]string, error) {
	return world.CollectGraphPathStepWithKeys(
		ctx,
		w,
		clusterKeys,
		world.GraphPathDirectionOut,
		PredClusterToWorker.String(),
		clusterGraphPathLimit,
	)
}

// ListWorkerClusters lists all Cluster object keys linked to the Worker.
func ListWorkerClusters(ctx context.Context, w world.WorldState, workerKeys ...string) ([]string, error) {
	return world.CollectGraphPathStepWithKeys(
		ctx,
		w,
		workerKeys,
		world.GraphPathDirectionIn,
		PredClusterToWorker.String(),
		clusterGraphPathLimit,
	)
}

// CollectClusterWorkers collects all Worker linked to by the Cluster.
// If any of the linked states are invalid, returns an error.
func CollectClusterWorkers(
	ctx context.Context,
	ws world.WorldState,
	clusterKeys ...string,
) ([]*forge_worker.Worker, []string, error) {

	// List the worker keys linked to the clusters.
	kpObjectKeys, err := ListClusterWorkers(ctx, ws, clusterKeys...)
	if err != nil {
		return nil, nil, err
	}

	// Load each linked worker body.
	states := make([]*forge_worker.Worker, len(kpObjectKeys))
	for i, objKey := range kpObjectKeys {
		states[i], err = world.LookupObjectBody[forge_worker.Worker](ctx, ws, objKey)
		if err != nil {
			return nil, nil, err
		}
	}

	return states, kpObjectKeys, nil
}
