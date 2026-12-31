package execution_controller

import (
	"context"
	"slices"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_transaction "github.com/s4wave/spacewave/forge/execution/tx"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// targetWorldInput is the default input name for the target world.
const targetWorldInput = "world"

// executeWithConfig is the routine to execute the Execution controller. When the
// run ends on its own, it wakes the control loop to reclaim an Execution the run
// left unsettled: losing the lease writes nothing the World watch would report.
func (c *Controller) executeWithConfig(rctx context.Context, execConf *ExecConfig) error {
	// Renew the granted claim together with the Worker's other claims.
	worker, releaseWorker := c.acquireClaimWorker()
	defer releaseWorker()

	// Let an earlier run of this Execution drain, also one of a controller that
	// was released since. The lease is not renewed meanwhile, so a run that never
	// drains does not keep the Execution from other peers.
	releaseRun, waited, err := worker.admitRun(rctx, c.conf.GetObjectKey())
	if err != nil {
		return err
	}
	defer releaseRun()

	// Do not run a target that the earlier run settled as it ended. The control
	// loop observes the change, and starts a run for another claim by itself.
	claim := execConf.GetExecution().GetClaim()
	if waited && !c.holdsClaim(rctx, claim) {
		c.le.Debug("execution changed while an earlier run drained")
		return nil
	}

	// Keep the claim alive on the Worker's cadence.
	renew := func(ctx context.Context, expiry time.Time) error {
		return worker.renew(ctx, c.conf.GetObjectKey(), claim, expiry, c.peerID)
	}
	nextRenewal := func(now time.Time) time.Time { return worker.nextRenewal(now, c.claimLease) }
	lease := newCadenceLease(c.le, claim.GetLeaseExpiresAt().AsTime(), c.claimLease, renew, nextRenewal)

	// Run the target until it settles or its lease ends.
	err = lease.Execute(rctx, func(ctx context.Context) error {
		return c.executeClaimed(ctx, execConf)
	})

	// A canceled routine was replaced or stopped, so its claim may still run.
	if rctx.Err() != nil {
		return err
	}

	// Give up the claim's epoch after the target drained, and leave recovery to
	// the reclaim. Returning an error would let a restarted controller run the
	// routine again under the epoch it gave up.
	if err != nil {
		c.le.WithError(err).Warn("execution run ended without settling")
	}
	c.endedClaim.Store(claim)
	c.objLoop.Wake()
	return nil
}

// holdsClaim reports whether the Execution is still unsettled under claim. It
// returns true when the World does not answer, since the claim fences the writes
// of a run that goes on.
func (c *Controller) holdsClaim(ctx context.Context, claim *forge_execution.Claim) bool {
	current, err := world.LookupObjectBody[forge_execution.Execution](ctx, c.ws, c.conf.GetObjectKey())
	if err != nil {
		return !errors.Is(err, world.ErrObjectNotFound)
	}
	return !current.IsComplete() &&
		current.GetClaim().GetClaimId() == claim.GetClaimId() &&
		current.GetClaim().GetEpoch() == claim.GetEpoch()
}

// executeClaimed executes and settles one target while its Lease retains custody.
func (c *Controller) executeClaimed(claimCtx context.Context, execConf *ExecConfig) error {
	// Interrupt setup and target execution, but retain the routine context for
	// the durable completion after processExec has drained and closed the target.
	ctx, ctxCancel := context.WithCancel(claimCtx)
	defer ctxCancel()
	canceled := c.canceled.Load().ctx
	stopCancel := context.AfterFunc(canceled, ctxCancel)
	defer stopCancel()
	if canceled.Err() != nil {
		ctxCancel()
	}

	// Keep interruptions under the live lease: a lost transport, and a write
	// the Space refused while its replay catches up. The refused write wrote
	// nothing, but an outcome that also wraps ErrDurabilityUnknown may have
	// landed, so it completes instead of running again.
	// Reconstructing the target resolves the replacement plugin without
	// completing the Execution.
	var execErr error
	retry := (&backoff.Backoff{}).Construct()
	for {
		// Run and drain each target before deciding whether it was interrupted.
		execErr = c.processExec(ctx, execConf, canceled)
		if claimCtx.Err() != nil {
			return nil
		}
		replayWaits := errors.Is(execErr, sobject.ErrReplayWaits) && !errors.Is(execErr, world.ErrDurabilityUnknown)
		if canceled.Err() != nil ||
			(!replayWaits && !errors.Is(execErr, srpc.ErrReset) && !errors.Is(execErr, srpc.ErrClosedBeforeCompletion)) {
			break
		}

		// Wait until the World takes writes again before running the target.
		if replayWaits {
			c.le.WithError(execErr).Debug("execution waits for the Space to catch up")
			if c.waitWritable(ctx) {
				// The World takes writes again, so the next wait starts short.
				retry.Reset()
			}
		}

		// Retain claim renewal while waiting to rejoin the plugin service.
		c.le.WithError(execErr).Debug("retrying interrupted execution")
		select {
		case <-ctx.Done():
		//gostyle:timer backoff
		case <-time.After(retry.NextBackOff()):
		}
	}

	// Retry the durable completion until it commits. A failed write, such as
	// a full disk, must not leave the Execution running with no routine.
	bo := (&backoff.Backoff{}).Construct()
	for {
		// Settle the target only while this controller retains its claim.
		err := c.completeExecution(claimCtx, execConf, canceled, execErr)
		var drainErr *drainError
		if err == nil || errors.As(err, &drainErr) {
			return err
		}
		if execution_transaction.IsClaimFenced(err) {
			return err
		}
		if claimCtx.Err() != nil {
			return nil
		}

		// Retry a transient completion failure within the committed lease.
		c.le.WithError(err).Warn("retrying execution completion")
		select {
		case <-claimCtx.Done():
			return nil
		//gostyle:timer backoff
		case <-time.After(bo.NextBackOff()):
		}
	}
}

// waitWritable returns once the Execution's World admits a write, ctx ends, or
// the World answers with something other than a replay wait. It opens and
// discards a write transaction: the World's write gate holds it while replay
// opens and refuses it with a *sobject.WriteWait while replay waits, whose
// Wake closes on the next change of the replay state. Any other answer
// returns at once, and the target's next run meets it. It reports whether the
// World admitted the write.
func (c *Controller) waitWritable(ctx context.Context) bool {
	for {
		// Ask the World's write gate whether it admits a write.
		tx, err := c.busEngine.NewTransaction(ctx, true)
		if err == nil {
			tx.Discard()
			return true
		}
		var wait *sobject.WriteWait
		if !errors.As(err, &wait) {
			return false
		}

		// Wait for the replay state to change, then ask again.
		select {
		case <-ctx.Done():
			return false
		case <-wait.Wake:
		}
	}
}

// drainError reports a canceled execution whose target failed while draining.
// Retrying its completion cannot succeed.
type drainError struct {
	// err is the target's failure while draining a canceled execution.
	err error
}

// Error returns the drain failure message.
func (e *drainError) Error() string {
	return "drain canceled execution: " + e.err.Error()
}

// Unwrap returns the target failure.
func (e *drainError) Unwrap() error {
	return e.err
}

// completeExecution records the execution result in one World transaction.
// canceled is done once the cancellation of this Execution was observed.
func (c *Controller) completeExecution(ctx context.Context, execConf *ExecConfig, canceled context.Context, execErr error) error {
	// Open the write transaction that records the result.
	completeTx, err := c.busEngine.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer completeTx.Discard()

	// Read the durable Execution state.
	exec, execObjState, err := forge_execution.LookupExecution(ctx, completeTx, c.conf.GetObjectKey())
	defer world.ReleaseObjectState(execObjState)
	if err != nil {
		return err
	}

	// The durable state decides cancellation: a cancel committed while the
	// target finished may not have been observed yet.
	canceling := exec.GetExecutionState() == forge_execution.State_ExecutionState_CANCELING || canceled.Err() != nil

	// Choose the result from the cancellation state and the target outcome.
	var res *forge_value.Result
	switch {
	case canceling && execErr != nil && !errors.Is(execErr, context.Canceled) && !errors.Is(execErr, srpc.ErrReset):
		return &drainError{err: execErr}
	case canceling:
		c.le.Info("marking execution as canceled after drain")
		res = forge_value.NewResultWithCanceled(errors.New("execution canceled"))
	case execErr != nil:
		c.le.WithError(execErr).Warn("marking execution as failed w/ error")
		res = forge_value.NewResultWithError(execErr)
	default:
		c.le.Info("marking execution as complete")
		res = forge_value.NewResultWithSuccess()
	}

	// Apply the completion under the execution's claim and commit it.
	txd := execution_transaction.NewTxComplete(
		res,
		execConf.GetExecution().GetClaim(),
	)
	if _, _, err := execObjState.ApplyObjectOp(ctx, txd, c.peerID); err != nil {
		return err
	}
	return completeTx.Commit(ctx)
}

// processExec processes the exec portion of the Target config.
//
// Transport interruptions are retried by executeClaimed. Handler errors become
// the execution result. canceled is done once the cancellation of this
// Execution was observed.
func (c *Controller) processExec(
	ctx context.Context,
	execConf *ExecConfig,
	canceled context.Context,
) error {
	// Skip target execution when its controller configuration is disabled or empty.
	tgt := execConf.GetTarget()
	tgtExecConf := tgt.GetExec()
	ctrlConf := tgtExecConf.GetController()
	exState := execConf.GetExecution()
	if tgtExecConf.GetDisable() || ctrlConf.GetId() == "" {
		return nil
	}

	// Bound controller configuration resolution by the configured deadline.
	resolveCtx := ctx
	tgtBus := c.bus
	if c.conf.GetResolveControllerConfigTimeout() != "" {
		dur, err := c.conf.ParseResolveControllerConfigTimeout()
		if err != nil {
			return err
		}
		var cancel func()
		resolveCtx, cancel = context.WithTimeout(resolveCtx, dur)
		defer cancel()
	}

	// Resolve and validate the execution controller configuration.
	cconf, err := ctrlConf.Resolve(resolveCtx, c.bus)
	if err != nil {
		if err == context.Canceled {
			return err
		}
		return errors.Wrap(err, "resolve exec controller config")
	}

	// Validate the resolved controller configuration before loading its factory.
	rCtrlConf := cconf.GetConfig()
	if err := rCtrlConf.Validate(); err != nil {
		return errors.Wrap(err, "validate exec controller config")
	}

	// Confirm the handler permits this controller execution.
	if err := c.CheckExecControllerConfig(ctx, rCtrlConf); err != nil {
		return err
	}

	// Load the factory for the configured controller.
	factoryAv, _, factoryRef, err := bus.ExecOneOff(
		ctx,
		c.bus,
		resolver.NewLoadFactoryByConfig(rCtrlConf),
		nil,
		nil,
	)
	if err != nil {
		return errors.Wrap(err, "load exec controller factory")
	}
	defer factoryRef.Release()

	// Require the factory directive to return a controller constructor.
	fac, facOk := factoryAv.GetValue().(resolver.LoadFactoryByConfigValue)
	if !facOk {
		return errors.New("load exec controller factory returned unexpected type")
	}

	// Construct the execution controller with its logger.
	le := c.le
	ctrl, err := fac.Construct(ctx, rCtrlConf, controller.ConstructOpts{
		Logger: le,
	})
	if err != nil {
		return errors.Wrap(err, "construct exec controller")
	}
	defer ctrl.Close()

	// Resolve the target world input when configured.
	var targetWorld forge_target.InputValueWorld
	if tgtWorldID := c.conf.GetInputWorld().GetEngineId(); tgtWorldID != "" {
		// Resolve the world only when the execution input is not already set.
		v, rel, err := c.conf.GetInputWorld().ResolveValue(ctx, tgtBus)
		if err != nil {
			return err
		}
		if rel != nil {
			defer rel()
		}
		if v != nil && !v.IsEmpty() {
			targetWorld = v
		}
	}

	// Resolve the controller input map against the target world.
	inputsValMap, err := forge_value.
		ValueSlice(exState.GetValueSet().GetInputs()).
		BuildValueMap(true, true)
	if err != nil {
		return err
	}

	// Resolve target inputs and retain their resources through execution.
	inputsMap, inputsUnresolved, inputsRelease, err := tgt.ResolveInputs(
		ctx,
		tgtBus,
		targetWorld,
		inputsValMap,
		forge_task.ResolveOutput,
	)
	if err != nil {
		return err
	}
	defer inputsRelease()

	// Reject unresolved inputs before controller execution.
	if len(inputsUnresolved) != 0 {
		inputNames := forge_target.GetInputsNames(inputsUnresolved)
		return errors.Errorf("found %d unset inputs: %s", len(inputNames), inputNames)
	}

	// Compare resolved inputs with the execution snapshot, ignoring peer-local
	// bucket IDs so multi-peer workers in the same Space agree on identical
	// roots and revisions.
	bucketID, err := c.worldBucketID(ctx)
	if err != nil {
		return err
	}
	inputValueSet := inputsMap.BuildValueSet()
	inputSet := withoutLocalBuckets(inputValueSet.GetInputs(), bucketID)
	exInputSet := withoutLocalBuckets(exState.GetValueSet().GetInputs(), bucketID)
	addedInputs, removedInputs, changedInputs := exInputSet.Compare(inputSet)

	// Read a World object that changed since the Execution was created at the
	// snapshot the Execution recorded. The Task ignores such a change too, unless
	// it watches the input, and then it cancels this Execution for a new one. The
	// recorded value holds the snapshot's blocks.
	changedInputs = slices.DeleteFunc(changedInputs, func(changed *forge_value.Value) bool {
		recorded := inputsValMap[changed.GetName()].Clone()
		if ref := recorded.GetWorldObjectSnapshot().GetRootRef(); ref.SizeVT() != 0 && ref.GetBucketId() == "" {
			ref.BucketId = bucketID
		}
		return inputsMap.PinWorldObject(changed.GetName(), recorded)
	})
	inputsDirty := len(addedInputs)+len(removedInputs)+len(changedInputs) != 0
	if inputsDirty {
		dirtyNames := forge_value.GetValuesNames(addedInputs, removedInputs, changedInputs)
		return errors.Errorf("found %d outdated inputs: %s", len(dirtyNames), dirtyNames)
	}

	// Add the default world input when no explicit value exists.
	if _, targetWorldOk := inputsMap[targetWorldInput]; !targetWorldOk && targetWorld != nil {
		inputsMap[targetWorldInput] = targetWorld
	}

	// Stage the values the Execution writes until the run ends, after its
	// outputs have adopted them.
	stage, err := c.ws.StageWorldState(ctx)
	if err != nil {
		return err
	}
	defer stage.Release()

	// Build the execution handle and pass it to the controller.
	execCtx := forge_target.WithExecCancelSignal(ctx, canceled.Done())
	execCtrlHandle := newExecControllerHandle(
		execCtx,
		c,
		c.ws,
		stage,
		exState.GetTimestamp(),
		exState.GetClaim(),
	)
	if execCtrl, execCtrlOk := ctrl.(forge_target.ExecController); execCtrlOk {
		err = execCtrl.InitForgeExecController(
			execCtx,
			inputsMap,
			execCtrlHandle,
		)
	} else if !c.conf.GetAllowNonExecController() {
		return ErrNotExecController
	} else {
		le.Debug("controller does not implement exec-controller interface")
	}
	if ctx.Err() != nil {
		return context.Canceled
	}
	if err != nil {
		if err == context.Canceled {
			return err
		}
		return errors.Wrap(err, "init exec controller")
	}

	return c.executeTargetController(execCtx, tgtBus, ctrl)
}

// executeTargetController runs a resolved target controller through its local
// lifecycle.
func (c *Controller) executeTargetController(
	ctx context.Context,
	tgtBus bus.Bus,
	ctrl controller.Controller,
) error {
	// Execute the target controller and measure its lifetime for failure logging.
	c.le.
		WithField("controller-id", ctrl.GetControllerInfo().Id).
		Info("starting exec controller")
	t1 := time.Now()
	err := tgtBus.ExecuteController(ctx, ctrl)
	durLe := c.le.WithField("exec-dur", time.Since(t1))
	if err != nil {
		switch {
		case ctx.Err() != nil && errors.Is(err, context.Canceled):
		case errors.Is(err, srpc.ErrClosedBeforeCompletion):
			// The target gave up this invocation and asks for a rerun under the
			// same claim, as when its plugin is replaced.
			durLe.WithError(err).Info("exec controller interrupted")
		default:
			durLe.WithError(err).Warn("exec controller failed")
		}
		return err
	}

	// Report successful target completion with its execution duration.
	durLe.Debug("exec controller completed")
	return nil
}

// worldBucketID returns this peer's ID of the bucket that holds the World, which
// the Execution's own root names. Costs one object read.
func (c *Controller) worldBucketID(ctx context.Context) (string, error) {
	// Find the Execution.
	obj, err := world.MustGetObject(ctx, c.ws, c.conf.GetObjectKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return "", err
	}

	// Take the bucket from its root.
	ref, _, err := obj.GetRootRef(ctx)
	return ref.GetBucketId(), err
}

// withoutLocalBuckets returns a shallow copy of vals without peer-local bucket
// IDs, so two peers in the same Space compare equal when their object keys, roots,
// transforms, and revisions match. It clears bucketID, the ID of the World's own
// bucket, which a Task stores no input with, and every ID in a
// WorldObjectSnapshot. A bucket ref to another bucket keeps its ID.
func withoutLocalBuckets(vals []*forge_value.Value, bucketID string) forge_value.ValueSlice {
	// Clone only values that name a bucket to clear.
	out := make(forge_value.ValueSlice, len(vals))
	for i, v := range vals {
		v = v.WithoutBucketID(bucketID)
		snap := v.GetWorldObjectSnapshot()
		ref := snap.GetRootRef()
		if snap == nil || ref == nil || ref.GetBucketId() == "" {
			out[i] = v
			continue
		}
		vCopy := v.CloneVT()
		vCopy.WorldObjectSnapshot.RootRef.BucketId = ""
		out[i] = vCopy
	}
	return out
}
