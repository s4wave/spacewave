package worker_controller

import (
	"context"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	cluster_controller "github.com/s4wave/spacewave/forge/cluster/controller"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	exec_controller "github.com/s4wave/spacewave/forge/execution/controller"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	pass_controller "github.com/s4wave/spacewave/forge/pass/controller"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_controller "github.com/s4wave/spacewave/forge/task/controller"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/sirupsen/logrus"
)

// objectTracker watches a managed object and retains its controller demand.
type objectTracker struct {
	// c is the Worker controller that retains this tracker.
	c *Controller
	// objKey identifies the managed object.
	objKey string

	// objLoop watches managed-object revisions.
	objLoop *world_control.WatchLoop
	// loopCtx is the tracker lifetime context set by execute.
	loopCtx context.Context

	// ctrlRef holds the active controller directive reference.
	ctrlRef directive.Reference
	// ctrlObjType is the running controller type.
	ctrlObjType string
	// desiredObjType is the most recently reconciled executable type.
	desiredObjType string
}

// newObjectTracker constructs a new object tracker routine.
func (c *Controller) newObjectTracker(key string) (keyed.Routine, *objectTracker) {
	// Create the tracker and its World revision watch loop.
	tr := &objectTracker{
		c:      c,
		objKey: key,
	}
	tr.objLoop = world_control.NewWatchLoop(
		c.le.WithField("object-loop", "object-tracker"),
		key,
		tr.processAssignedState,
	)
	return tr.execute, tr
}

// execute runs the World revision watch directly and releases controller
// demand when the tracker exits.
func (t *objectTracker) execute(ctx context.Context) error {
	// Record the tracker lifetime context and ensure controller cleanup on exit.
	t.loopCtx = ctx
	defer t.clearController()
	t.c.le.Debugf("starting object tracker: %s", t.objKey)
	return world_control.ExecuteBusWatchLoop(
		ctx,
		t.c.bus,
		t.c.conf.GetEngineId(),
		true,
		t.objLoop,
	)
}

// clearController releases any active controller directive reference.
func (t *objectTracker) clearController() {
	if t.ctrlRef != nil {
		t.ctrlRef.Release()
		t.ctrlRef = nil
	}
	t.ctrlObjType = ""
}

// applyObjectType reconciles controller demand directly without spawning an
// extra watcher or controller-holding goroutine per tracked object.
func (t *objectTracker) applyObjectType(objType string) {
	// Record the reconciled type for tests and return early when unchanged.
	t.desiredObjType = objType
	if t.ctrlObjType == objType {
		return
	}
	t.clearController()
	if objType == "" || t.c.bus == nil || t.loopCtx == nil {
		return
	}

	// Build the controller config for the executable type.
	ctrlConf, err := t.buildCtrlConf(objType)
	if err != nil {
		if t.loopCtx.Err() == nil || !errors.Is(err, context.Canceled) {
			t.c.le.WithError(err).Warn("unable to start object controller")
		}
		return
	}
	if ctrlConf == nil {
		return
	}

	// Add the controller directive directly on the tracker lifetime context.
	t.c.le.
		WithField("config-id", ctrlConf.GetConfigID()).
		WithField("obj-type", objType).
		Debugf("starting controller for object: %s", t.objKey)
	_, diRef, err := t.c.bus.AddDirective(t.loopCtx, resolver.NewLoadControllerWithConfig(ctrlConf), nil)
	if err != nil {
		if t.loopCtx.Err() == nil || !errors.Is(err, context.Canceled) {
			t.c.le.WithError(err).Warn("unable to start object controller")
		}
		return
	}
	t.ctrlRef = diRef
	t.ctrlObjType = objType
}

// buildCtrlConf builds the controller config for a given object type.
func (t *objectTracker) buildCtrlConf(objType string) (config.Config, error) {
	// Select the controller for the managed object's Forge type.
	engineID := t.c.conf.GetEngineId()
	objKey := t.objKey
	peerID := t.c.peerID
	switch objType {
	case forge_cluster.ClusterTypeID:
		return cluster_controller.NewConfig(engineID, objKey, peerID), nil
	case forge_task.TaskTypeID:
		return task_controller.NewConfig(engineID, objKey, peerID, t.c.conf.GetAssignSelf()), nil
	case forge_pass.PassTypeID:
		return pass_controller.NewConfig(engineID, objKey, peerID, t.c.conf.GetAssignSelf()), nil
	case forge_execution.ExecutionTypeID:
		conf := exec_controller.NewConfig(
			engineID,
			objKey,
			peerID,
			&forge_target.InputWorld{EngineId: engineID},
		)
		conf.WorkerObjectKey = t.c.objKey
		conf.ClaimId = conf.BuildUniqueID()
		return conf, nil
	case forge_worker.WorkerTypeID:
		// The owning WorkerController already manages its worker object.
		return nil, nil
	default:
		return nil, errors.Wrap(world_types.ErrUnknownObjectType, objType)
	}
}

// processState reconciles the executable controller demand for the tracked
// object, skipping child controllers for completed terminal states.
func (t *objectTracker) processState(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	obj world.ObjectState, // may be nil if not found
	rootRef *bucket.ObjectRef, rev uint64,
) (waitForChanges bool, err error) {
	// Clear the running controller when reading or binding custody fails.
	objKey := t.objKey
	defer func() {
		if err != nil {
			t.applyObjectType("")
		}
	}()

	// Read the managed object type before choosing its controller.
	objType, err := world_types.GetObjectType(ctx, ws, objKey)
	if err != nil {
		return false, err
	}

	// Filter completed terminal objects and bind unplaced Executions before
	// retaining a child controller.
	switch objType {
	case forge_execution.ExecutionTypeID:
		return t.processExecutionState(ctx, ws, objKey)
	case forge_pass.PassTypeID:
		return t.processPassState(ctx, ws, objKey)
	case forge_task.TaskTypeID:
		return t.processTaskState(ctx, ws, objKey, rootRef)
	default:
		t.applyObjectType(objType)
		return true, nil
	}
}

// processExecutionState binds unplaced Executions and skips controller demand
// once the Execution is complete or owned exclusively by another Worker.
func (t *objectTracker) processExecutionState(
	ctx context.Context,
	ws world.WorldState,
	objKey string,
) (bool, error) {
	// Read the Execution body and drop controller demand once complete.
	execution, err := world.LookupObjectBody[forge_execution.Execution](ctx, ws, objKey)
	if err != nil {
		return false, err
	}
	if execution.IsComplete() {
		t.applyObjectType("")
		return true, nil
	}

	// Decide custody from the watched snapshot, opening a write transaction
	// only for an unbound Execution.
	placement, assigned, unbound := forge_execution.ExecutionCustody(execution, &forge_worker.Placement{
		WorkerObjectKey: t.c.objKey,
		PeerId:          t.c.peerID.String(),
	})
	if unbound {
		engine := world.NewBusEngine(ctx, t.c.bus, t.c.conf.GetEngineId())
		err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, tx world.WorldState) error {
			var err error
			assigned, err = forge_execution.BindExecutionWorker(ctx, tx, objKey, placement)
			return err
		})
		if err != nil {
			return false, err
		}
	}

	// For foreign Executions, retain controller demand only to recover active
	// claims whose Pass allows this Worker.
	if !assigned {
		if execution.GetClaim().SizeVT() == 0 {
			t.applyObjectType("")
			return true, nil
		}
		required, err := forge_pass.LookupExecutionPassPlacement(ctx, ws, objKey)
		if err != nil {
			return false, err
		}
		if required != nil && !required.EqualVT(placement) {
			t.applyObjectType("")
			return true, nil
		}
	}
	t.applyObjectType(forge_execution.ExecutionTypeID)
	return true, nil
}

// processPassState skips controller demand for completed Passes because
// pass_controller exits immediately on PassState_COMPLETE.
func (t *objectTracker) processPassState(
	ctx context.Context,
	ws world.WorldState,
	objKey string,
) (bool, error) {
	// Read the Pass body and release its controller once complete.
	pass, err := world.LookupObjectBody[forge_pass.Pass](ctx, ws, objKey)
	if err != nil {
		return false, err
	}
	if pass.IsComplete() {
		t.applyObjectType("")
		return true, nil
	}
	t.applyObjectType(forge_pass.PassTypeID)
	return true, nil
}

// processTaskState skips controller demand for completed Tasks that are
// canceled or have no watched inputs and an unchanged Target; any future Task
// or Target mutation wakes this tracker's WatchLoop to start task_controller.
func (t *objectTracker) processTaskState(
	ctx context.Context,
	ws world.WorldState,
	objKey string,
	rootRef *bucket.ObjectRef,
) (bool, error) {
	// Read the Task body and embedded Target snapshot.
	taskState, taskTarget, err := lookupTaskWithTarget(ctx, ws, objKey, rootRef)
	if err != nil {
		return false, err
	}
	if !taskState.IsComplete() {
		t.applyObjectType(forge_task.TaskTypeID)
		return true, nil
	}

	// Canceled complete Tasks stay stopped until edited.
	if taskState.GetResult().GetCanceled() {
		t.applyObjectType("")
		return true, nil
	}

	// Non-canceled complete Tasks need task_controller only when their linked
	// Target changed or declares watched inputs.
	tgt, _, err := forge_task.LookupTaskTarget(ctx, ws, objKey)
	if err == nil && tgt != nil && taskTarget.EqualVT(tgt) && !targetWatchesInputs(tgt) {
		t.applyObjectType("")
		return true, nil
	}
	t.applyObjectType(forge_task.TaskTypeID)
	return true, nil
}

// lookupTaskWithTarget reads a Task body and its embedded Target ref from
// rootRef when available, or via objKey lookup in ws.
func lookupTaskWithTarget(
	ctx context.Context,
	ws world.WorldState,
	objKey string,
	rootRef *bucket.ObjectRef,
) (*forge_task.Task, *forge_target.Target, error) {
	// Resolve rootRef when called outside WatchLoop (such as ProcessObject).
	if rootRef == nil {
		obj, err := world.MustGetObject(ctx, ws, objKey)
		if err != nil {
			return nil, nil, err
		}
		defer world.ReleaseObjectState(obj)
		rootRef, _, err = obj.GetRootRef(ctx)
		if err != nil {
			return nil, nil, err
		}
	}

	// Unmarshal the Task body and follow its Target block reference.
	var taskState *forge_task.Task
	var taskTarget *forge_target.Target
	_, err := world.AccessObject(ctx, ws.AccessWorldState, rootRef, func(bcs *block.Cursor) error {
		var berr error
		taskState, berr = forge_task.UnmarshalTask(ctx, bcs)
		if berr == nil {
			taskTarget, _, berr = taskState.FollowTargetRef(ctx, bcs)
		}
		return berr
	})
	return taskState, taskTarget, err
}

// targetWatchesInputs reports whether any input on tgt watches external
// changes, which requires task_controller to stay running after completion.
func targetWatchesInputs(tgt *forge_target.Target) bool {
	for _, in := range tgt.GetInputs() {
		if in.GetWatchChanges() {
			return true
		}
	}
	return false
}

// processAssignedState releases retired objects after their final result is
// durable, and retains ordinary controller demand for live work.
//
// A released object's tracker keeps watching until the Worker's watch loop
// sees the assignment gone and removes it. That loop may see a release and a
// retry's new assignment in one run, find its keys unchanged and restart
// nothing, so the tracker itself starts the reopened object.
func (t *objectTracker) processAssignedState(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	obj world.ObjectState,
	rootRef *bucket.ObjectRef, rev uint64,
) (bool, error) {
	// Decide from the watched state, so live objects open no write transaction.
	retired, err := forge_task.ObjectReadyToRetire(ctx, ws, t.objKey)
	if err != nil {
		return false, err
	}

	// Decide again and release in one write transaction: each access to ws is
	// its own transaction, so a retry could commit between them and lose the
	// assignment it restored.
	if retired {
		engine := world.NewBusEngine(ctx, t.c.bus, t.c.conf.GetEngineId())
		err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, tx world.WorldState) error {
			var err error
			retired, err = forge_task.ReconcileRetiredObject(ctx, tx, t.objKey)
			return err
		})
		if err != nil {
			return false, err
		}
	}
	if retired {
		t.applyObjectType("")
		return true, nil
	}

	// Preserve normal reactive demand until one-shot work is fully settled.
	return t.processState(ctx, le, ws, obj, rootRef, rev)
}

// _ is a type assertion
var _ world_control.WatchLoopHandler = (*objectTracker)(nil).processState
