//go:build !tinygo

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/pkg/errors"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
)

const (
	// stopIncomplete tells a user why a sandbox that should stop still runs. It has
	// no details, because each new message would start another pass at once.
	stopIncomplete = "the sandbox did not stop completely; its Device tries again"
	// orphanedDaemonMessage explains why a sandbox owned by a crashed daemon
	// transitioned to FAILED on startup.
	orphanedDaemonMessage = "hosting daemon restarted before sandbox stopped"
)

// sandboxExit is how a run ended by itself.
type sandboxExit struct {
	// state is the state the exit leaves the sandbox in.
	state s4wave_sandbox.SandboxLifecycleState
	// message says what went wrong, or is empty.
	message string
}

// stopInstance ends inst's streams, stops its runtime and releases its cursors.
// It does nothing for nil or a stopped instance, and waits for another stop of
// the same instance. After an error the instance stays active, because a new run
// would share its files, and the next call tries again.
func (r *Reconciler) stopInstance(ctx context.Context, inst *managedSandbox) error {
	// Keep requests off the run and its exit away from watchExit.
	if inst == nil {
		return nil
	}
	r.mtx.Lock()
	inst.ending = true
	r.mtx.Unlock()

	// Stop it once.
	release, err := inst.stopMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if inst.stopped {
		return nil
	}
	inst.releaseStreams()
	if inst.runtime != nil {
		receipt, err := inst.runtime.Stop(ctx, inst.runtimeID)
		if err == nil && !receipt.GetRuntimeStopped() {
			err = errors.New("the runtime did not confirm the stop")
		}
		if err != nil {
			// A mount may still serve the cursors, so keep them.
			return errors.Wrap(err, "sandbox did not stop: "+inst.objectKey)
		}
		inst.lostWrites = receipt.GetLostWrites()
	}
	if inst.lostWrites != "" {
		r.le.WithField("sandbox", inst.objectKey).Warn("sandbox lost writes: " + inst.lostWrites)
	}

	// Forget it.
	inst.cursors.release()
	inst.stopped = true
	r.mtx.Lock()
	if r.active[inst.objectKey] == inst {
		delete(r.active, inst.objectKey)
	}
	r.mtx.Unlock()
	return nil
}

// releaseStreams ends the watch for the exit, the calls and the display of the
// run, each once. The caller holds stopMtx.
func (m *managedSandbox) releaseStreams() {
	// End the watch for the exit.
	if m.stopWatch != nil {
		m.stopWatch()
		m.stopWatch = nil
	}

	// End the handlers and the display.
	for _, release := range []*func(){&m.releaseTerminal, &m.releaseCommands, &m.releaseGuest, &m.releaseDisplay} {
		if *release != nil {
			(*release)()
			*release = nil
		}
	}

	// Close the display's attachment last.
	if m.closeAttach != nil {
		_ = m.closeAttach()
		m.closeAttach = nil
	}
}

// withLostWrites appends the writes a stopped inst lost to message.
func (m *managedSandbox) withLostWrites(message string) string {
	// Join the two.
	if m == nil || m.lostWrites == "" {
		return message
	}
	if message != "" {
		message += "; "
	}
	return message + "lost writes: " + m.lostWrites
}

// takeExit gives the caller the exit of inst to report. It returns nil when inst
// did not end by itself, and also when another caller took the exit, which taken
// then says. Only one of watchExit and a pass may answer for a run.
func (r *Reconciler) takeExit(inst *managedSandbox) (exit *sandboxExit, taken bool) {
	// Leave none for the next caller.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if inst.exitTaken || inst.exit == nil {
		return nil, inst.exitTaken
	}
	inst.exitTaken = true
	return inst.exit, false
}

// watchExit waits until inst ends by itself, cancels any in-flight display
// attach, stops its runtime, and reports how it ended once boot registration
// finishes. A pass takes over when the runtime does not stop.
func (r *Reconciler) watchExit(
	ctx context.Context,
	inst *managedSandbox,
	wait func(context.Context) (int, string, error),
	onExit func(),
	bootDone <-chan struct{},
) {
	// Wait for the exit, cancel any in-flight attach, and classify the status.
	code, _, err := wait(ctx)
	if onExit != nil {
		onExit()
	}
	exit := &sandboxExit{state: s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT}
	if err != nil {
		exit.message = err.Error()
	} else if code != 0 {
		exit.message = "sandbox exited with non-zero status"
	}
	if exit.message != "" {
		exit.state = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED
	}

	// Leave a run that is being stopped to whoever stops it.
	r.mtx.Lock()
	if ctx.Err() != nil || inst.ending {
		r.mtx.Unlock()
		return
	}
	inst.ending, inst.exit = true, exit
	gen := inst.generation
	r.endedGen[inst.objectKey] = gen
	r.mtx.Unlock()

	// Wait for boot registration to finish so exit reporting never races ahead
	// of registerRunningInstance's initial observation.
	if bootDone != nil {
		<-bootDone
	}

	// Stop the runtime, which cleans up after the exit.
	stopCtx := context.WithoutCancel(ctx)
	if err := r.stopInstance(stopCtx, inst); err != nil {
		r.le.WithError(err).Warn("cleanup of ended sandbox incomplete")
		r.wake()
		return
	}
	if exit, _ := r.takeExit(inst); exit != nil {
		r.commitObservation(stopCtx, inst.objectKey, gen, exit.state, inst.backendID, "", "", inst.withLostWrites(exit.message))
	}
}

// reapOrphanedObservation stops any lingering backend runtime for a sandbox
// left BOOTING or RUNNING by a dead daemon epoch on this Device, removes any
// stale Device display capability, and records FAILED so the sandbox does not
// remain stuck in BOOTING or RUNNING.
func (r *Reconciler) reapOrphanedObservation(ctx context.Context, objKey string, sb *s4wave_sandbox.Sandbox) error {
	// Confirm any lingering runtime for this generation has stopped.
	gen := sb.GetRunGeneration()
	backendID := sb.GetBackendId()
	if err := r.stopUntrackedRuntime(ctx, objKey, backendID, gen); err != nil {
		return err
	}

	// Remove any stale virtual display capability published by the dead daemon.
	if deviceKey := r.currentDeviceKey(); deviceKey != "" {
		r.unpublishDeviceDisplayCapability(ctx, deviceKey, sandboxDisplayCapabilityID(objKey))
	}

	// Mark this generation ended and transition the sandbox out of BOOTING/RUNNING.
	r.recordEndedGeneration(objKey, gen)
	return r.recordObservation(
		ctx, objKey, gen,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED,
		backendID, sb.GetActiveCheckpointKey(), "", orphanedDaemonMessage,
	)
}

// stopUntrackedRuntime stops a runtime generation that no active instance
// tracks on this Reconciler (for example after an abrupt daemon crash).
func (r *Reconciler) stopUntrackedRuntime(ctx context.Context, objKey, backendID string, gen uint64) error {
	// Resolve the backend adapter when one is registered for this sandbox.
	if r.registry == nil || backendID == "" || gen == 0 {
		return nil
	}
	rt, ok := r.registry.Get(backendID)
	if !ok {
		return nil
	}

	// Confirm the orphaned generation's runtime has stopped.
	runtimeID := sanitizeSandboxRuntimeID(objKey, gen)
	receipt, err := rt.Stop(ctx, runtimeID)
	if err == nil && !receipt.GetRuntimeStopped() {
		err = errors.New("the runtime did not confirm the stop")
	}
	if err != nil {
		return errors.Wrap(err, "orphaned sandbox did not stop: "+objKey)
	}
	return nil
}

// finishRun completes the end of inst, which a failed stop or an exit began. It
// reports whether sb asks for a new run. If not, it reports how inst ended, unless
// watchExit already does.
func (r *Reconciler) finishRun(ctx context.Context, sb *s4wave_sandbox.Sandbox, inst *managedSandbox) (bool, error) {
	// Stop it.
	if err := r.stopInstance(ctx, inst); err != nil {
		return false, err
	}

	// Leave the answer to the new run.
	exit, taken := r.takeExit(inst)
	switch sb.GetDesiredState() {
	case s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING:
		if sb.GetRunGeneration() > inst.generation {
			return true, nil
		}
	}

	// Report the end once. A run without an exit was stopped.
	if taken {
		return false, nil
	}
	if exit == nil {
		exit = &sandboxExit{state: s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT}
	} else {
		r.recordEndedGeneration(inst.objectKey, sb.GetRunGeneration())
	}
	return false, r.recordObservation(
		ctx, inst.objectKey, sb.GetRunGeneration(), exit.state,
		inst.backendID, "", "", inst.withLostWrites(exit.message),
	)
}

// keepRunning answers a request to run a sandbox that runs. It reports the live
// run at a new generation, as for a new run, so whoever asked can tell the answer
// from an older report.
func (r *Reconciler) keepRunning(ctx context.Context, sb *s4wave_sandbox.Sandbox, inst *managedSandbox) error {
	// Answer each request once.
	if sb.GetRunGeneration() <= inst.generation {
		return nil
	}
	gen := sb.GetRunGeneration() + 1
	if err := r.recordObservation(
		ctx, inst.objectKey, gen,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING,
		inst.backendID, sb.GetActiveCheckpointKey(), inst.displayObjKey, "",
	); err != nil {
		return err
	}

	// Report the exit at that generation too.
	r.mtx.Lock()
	inst.generation = gen
	r.mtx.Unlock()
	return nil
}

// stopSandbox answers a stop request. It stops inst, if this Device has one, and
// commits DORMANT once it stopped. A sandbox another Device runs is left to that
// Device.
func (r *Reconciler) stopSandbox(ctx context.Context, objKey string, sb *s4wave_sandbox.Sandbox, inst *managedSandbox) error {
	// Leave another Device's run alone.
	if inst == nil && r.isHostedByOtherDevice(sb, sb.GetObservedState()) {
		return nil
	}

	// Stop it, and say so when that fails.
	backendID := sb.GetBackendId()
	if inst != nil {
		backendID = inst.backendID
	}
	if inst == nil && r.isOrphanedLocalObservation(sb, sb.GetObservedState()) {
		gen := sb.GetRunGeneration()
		if err := r.stopUntrackedRuntime(ctx, objKey, backendID, gen); err != nil {
			return err
		}
		if gen > 1 {
			if err := r.stopUntrackedRuntime(ctx, objKey, backendID, gen-1); err != nil {
				return err
			}
		}
		if deviceKey := r.currentDeviceKey(); deviceKey != "" {
			r.unpublishDeviceDisplayCapability(ctx, deviceKey, sandboxDisplayCapabilityID(objKey))
		}
	}
	if err := r.stopInstance(ctx, inst); err != nil {
		if sb.GetErrorMessage() != stopIncomplete {
			r.commitObservation(
				ctx, objKey, sb.GetRunGeneration(),
				s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING,
				backendID, "", "", stopIncomplete,
			)
		}
		return err
	}

	// Answer the stop request, which has a newer generation than the instance it
	// stopped. The World drops a report of an older generation.
	r.commitObservation(
		ctx, objKey, sb.GetRunGeneration(),
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT,
		backendID, sb.GetActiveCheckpointKey(), "", inst.withLostWrites(""),
	)
	return nil
}
