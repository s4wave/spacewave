package forge_task

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
)

const taskGraphPathLimit uint32 = 1_000_000

// CheckTaskType checks the type graph quad for a Task.
func CheckTaskType(ctx context.Context, ws world.WorldState, objKey string) error {
	return world_types.CheckObjectType(ctx, ws, objKey, TaskTypeID)
}

// LookupTask looks up a task in the world.
func LookupTask(ctx context.Context, ws world.WorldState, objKey string) (*Task, world.ObjectState, error) {
	return world.LookupObject[Task](ctx, ws, objKey)
}

// LookupTaskBody looks up a Task body in the world.
func LookupTaskBody(ctx context.Context, ws world.WorldState, objKey string) (*Task, error) {
	return world.LookupObjectBody[Task](ctx, ws, objKey)
}

// ListTaskPasses lists all Pass object keys that are linked to by the Task.
func ListTaskPasses(ctx context.Context, w world.WorldState, taskKeys ...string) ([]string, error) {
	return world.CollectGraphPathStepWithKeys(
		ctx,
		w,
		taskKeys,
		world.GraphPathDirectionOut,
		PredTaskToPass.String(),
		taskGraphPathLimit,
	)
}

// CollectTaskPasses collects all active Pass linked to by the Task.
// If any of the linked states are invalid, returns an error.
func CollectTaskPasses(
	ctx context.Context,
	ws world.WorldState,
	taskKeys ...string,
) ([]*forge_pass.Pass, []*forge_target.Target, []string, error) {
	// Collect the Pass object keys linked to the requested Tasks.
	kpObjectKeys, err := ListTaskPasses(ctx, ws, taskKeys...)
	if err != nil {
		return nil, nil, nil, err
	}

	// Load and validate every linked Pass together with its Target.
	states := make([]*forge_pass.Pass, len(kpObjectKeys))
	tgts := make([]*forge_target.Target, len(kpObjectKeys))
	for i, objKey := range kpObjectKeys {
		states[i], tgts[i], err = forge_pass.LookupPass(ctx, ws, objKey)
		if err == nil {
			err = states[i].Validate(false)
		}
		if err != nil {
			return nil, nil, nil, errors.Wrapf(err, "passes[%s]", objKey)
		}
	}

	return states, tgts, kpObjectKeys, nil
}

// LookupTaskPass looks up the task pass with the given nonce.
// Queries via the <value> field, which must be set correctly.
// If not found, returns nil, "", nil
// If nonce = 0, looks up any pass associated with the task.
func LookupTaskPass(
	ctx context.Context,
	ws world.WorldState,
	taskKey string,
	nonce uint64,
) (*forge_pass.Pass, *forge_target.Target, string, error) {
	// Find the Task link for the requested Pass nonce.
	gqs, err := ws.LookupGraphQuads(ctx, NewTaskToPassQuad(taskKey, "", nonce), 1)
	if err != nil {
		return nil, nil, "", err
	}

	// Return an absent Pass when the Task has no matching link.
	if len(gqs) == 0 {
		return nil, nil, "", nil
	}

	// Decode the linked Pass object key from the graph quad.
	gq := gqs[0]
	passKey, err := world.GraphValueToKey(gq.GetObj())
	if err != nil {
		return nil, nil, "", err
	}

	// Load the linked Pass and its Target from the World.
	pass, tgt, err := forge_pass.LookupPass(ctx, ws, passKey)
	if err != nil {
		return nil, nil, passKey, err
	}
	return pass, tgt, passKey, nil
}

// LookupCurrentTaskPass looks up the Pass at the Task's PassNonce, the only
// Pass of the Task that can be unfinished: TxStart admits a new Pass only after
// every earlier Pass is complete, and a Pass completes only after its
// Executions drain. So cancellation and liveness checks read this one Pass
// instead of the Task's whole history. A Task that has never started returns
// nil, "", nil.
func LookupCurrentTaskPass(
	ctx context.Context,
	ws world.WorldState,
	taskKey string,
	task *Task,
) (*forge_pass.Pass, string, error) {
	// Nonce 0 would match any Pass, so a never-started Task has none.
	nonce := task.GetPassNonce()
	if nonce == 0 {
		return nil, "", nil
	}
	pass, _, passKey, err := LookupTaskPass(ctx, ws, taskKey, nonce)
	return pass, passKey, err
}

// listTaskTargets lists all Target object keys that are linked to by the Tasks.
// Only 1 target is expected to be linked to each Task at any given time.
func listTaskTargets(ctx context.Context, w world.WorldState, taskKeys ...string) ([]string, error) {
	return world.CollectGraphPathStepWithKeys(
		ctx,
		w,
		taskKeys,
		world.GraphPathDirectionOut,
		PredTaskToTarget.String(),
		taskGraphPathLimit,
	)
}

// collectTaskTargets collects all active Target linked to by the Tasks.
// If any of the linked states are invalid, returns an error.
func collectTaskTargets(
	ctx context.Context,
	ws world.WorldState,
	taskKeys ...string,
) ([]*forge_target.Target, []string, error) {
	// Collect the Target object keys linked to the requested Tasks.
	kpObjectKeys, err := listTaskTargets(ctx, ws, taskKeys...)
	if err != nil {
		return nil, nil, err
	}

	// Load and validate every Target linked to the Tasks.
	states := make([]*forge_target.Target, len(kpObjectKeys))
	for i, objKey := range kpObjectKeys {
		states[i], err = forge_target.LookupTarget(ctx, ws, objKey)
		if err == nil {
			err = states[i].Validate()
		}
		if err != nil {
			return nil, nil, errors.Wrapf(err, "targets[%s]", objKey)
		}
	}

	return states, kpObjectKeys, nil
}

// LookupTaskTarget looks up a single Target for a given Task.
// Returns nil, nil if no Target is resolved.
// Returns an error if more than one Target is resolved.
func LookupTaskTarget(
	ctx context.Context,
	ws world.WorldState,
	taskKey string,
) (*forge_target.Target, string, error) {
	tgts, tgtKeys, err := collectTaskTargets(ctx, ws, taskKey)
	if err != nil || len(tgts) == 0 {
		return nil, "", err
	}
	if len(tgtKeys) != 1 {
		return tgts[0], tgtKeys[0], errors.Errorf(
			"task[%s]: expected single target but found %d",
			taskKey, len(tgtKeys),
		)
	}
	return tgts[0], tgtKeys[0], nil
}

// LinkTaskCached creates a graph link from a Task to a previous Task whose
// result is inherited.
func LinkTaskCached(ctx context.Context, ws world.WorldState, taskKey, cachedTaskKey string) error {
	return ws.SetGraphQuad(ctx, newTaskToCachedQuad(taskKey, cachedTaskKey))
}

// LookupTaskCached looks up the cached task linked to a given task.
// Returns "", nil if no cached task is linked.
func LookupTaskCached(ctx context.Context, ws world.WorldState, taskKey string) (string, error) {
	gqs, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad(
		world.KeyToGraphValue(taskKey).String(),
		PredTaskToCached.String(),
		"",
		"",
	), 1)
	if err != nil || len(gqs) == 0 {
		return "", err
	}
	return world.GraphValueToKey(gqs[0].GetObj())
}

// IsTaskResultCached reports whether a successful Task took the outputs of a
// previous Task, so that no work of its own produced them.
func IsTaskResultCached(ctx context.Context, ws world.WorldState, taskKey string, task *Task) (bool, error) {
	// Only a previous Task's outputs complete a Task that never started a Pass.
	// This holds after the previous Task and the link to it are deleted.
	if task.GetPassNonce() == 0 {
		return true, nil
	}

	// A Task whose earlier Pass failed can still take them on its retry.
	cached, err := LookupTaskCached(ctx, ws, taskKey)
	return cached != "", err
}
