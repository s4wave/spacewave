//go:build !tinygo

// Package s4wave_sandbox_reconciler reconciles spacewave/sandbox World objects
// on a host Forge Worker, driving SandboxRuntime lifecycle operations,
// publishing SOURCE_SANDBOX_VIRTUAL displays, and committing observations.
package s4wave_sandbox_reconciler

import (
	"cmp"
	"context"
	stderrors "errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_display "github.com/s4wave/spacewave/sdk/display"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
)

// sharedVirtualDisplayRegistry stores the host's SessionRegistry injected by
// the native composition root so Forge Workers can publish SOURCE_SANDBOX_VIRTUAL
// streams directly into media/display.
var sharedVirtualDisplayRegistry atomic.Pointer[display_virtual.SessionRegistry]

// SetVirtualDisplayRegistry binds the process-shared virtual display registry
// used by Forge Worker sandbox reconcilers.
func SetVirtualDisplayRegistry(reg *display_virtual.SessionRegistry) {
	sharedVirtualDisplayRegistry.Store(reg)
}

// managedSandbox tracks one live sandbox instance managed by Reconciler.
type managedSandbox struct {
	// objectKey is the spacewave/sandbox World object key.
	objectKey string
	// createdAt is the object's creation timestamp, which tells the object
	// the run belongs to from a later one created under the same key.
	createdAt *timestamp.Timestamp
	// runtimeID is the backend runtime identifier passed to SandboxRuntime.
	runtimeID string
	// backendID is the resolved Forge sandbox backend identifier.
	backendID string
	// runtime is the owning SandboxRuntime adapter.
	runtime forge_sandbox.SandboxRuntime
	// generation is the run_generation this run was last reported at. A later
	// request to run a sandbox that runs raises it. Only a reconcile pass writes
	// it, under Reconciler.mtx.
	generation uint64
	// displayCapID is the capability ID registered in SessionRegistry when GUI is active.
	displayCapID string
	// displayObjKey is the linked spacewave/display World object key.
	displayObjKey string
	// releaseDisplay stops the virtual display controller and unregisters the session.
	releaseDisplay func()
	// closeAttach tears down the GuestBridge DisplayAttachment on stop.
	closeAttach func() error
	// releaseTerminal unregisters the on-demand terminal stream handler on stop.
	releaseTerminal func()
	// releaseCommands stops serving command calls on stop.
	releaseCommands func()
	// releaseGuest unregisters the guest call handler and ends active calls.
	releaseGuest func()
	// stopWatch cancels the background Wait goroutine on intentional stop.
	stopWatch context.CancelFunc
	// cursors holds the Space UnixFS cursors the run reads, released after
	// the runtime stops.
	cursors *sandboxCursors

	// ending means the run ended or a stop of it began. The instance stays active
	// until its runtime stopped, but no request may use it. Guarded by
	// Reconciler.mtx.
	ending bool
	// exit says how a run ended by itself. It stays nil for a run that was
	// stopped. Guarded by Reconciler.mtx.
	exit *sandboxExit
	// exitTaken means a caller of takeExit reports exit. Guarded by
	// Reconciler.mtx.
	exitTaken bool
	// stopMtx is held while the runtime stops.
	stopMtx csync.Mutex
	// stopped means the runtime stopped and the cursors are released. Guarded by
	// stopMtx.
	stopped bool
	// lostWrites says which writes the run could not store. Guarded by stopMtx.
	lostWrites string
}

// Reconciler watches spacewave/sandbox World objects for one linked Forge
// Worker, drives SandboxRuntime lifecycle transitions, publishes live
// SOURCE_SANDBOX_VIRTUAL displays, and commits RecordSandboxObservationOp.
type Reconciler struct {
	// le logs reconciliation transitions and errors.
	le *logrus.Entry
	// b is the Worker's Session bus used to serve virtual display controllers.
	b bus.Bus
	// engine commits World ops for sandbox observations and display creation.
	engine world.Engine
	// ws is the live WorldState watched for spacewave/sandbox updates.
	ws world.WorldState
	// peerID is the local Worker peer ID authoring observation ops.
	peerID peer.ID
	// workerKey is the Forge Worker object key.
	workerKey string
	// registry holds the host's SandboxRuntime backends.
	registry *forge_sandbox.Registry
	// consent enforces local DevicePolicy consent on Start and Restore.
	consent forge_sandbox.PolicyConsent
	// virtualSessions publishes live virtual display sessions for media/display.
	virtualSessions *display_virtual.SessionRegistry
	// displayAttachTimeout bounds how long attachDisplay waits for GuestBridge
	// to finish booting and accept ATTACHMENT_KIND_DISPLAY.
	displayAttachTimeout time.Duration
	// displayAttachInterval is the backoff between GuestBridge dial attempts.
	displayAttachInterval time.Duration
	// mounts opens each sandbox's root and mounts.
	mounts *MountResolver

	// mtx guards the fields below up to wakeCh, and the fields of the active
	// instances that say so.
	mtx sync.Mutex
	// deviceKey is the Device object key hosting this Worker.
	deviceKey string
	// active maps spacewave/sandbox object keys to live managed instances.
	active map[string]*managedSandbox
	// failedGen records the last RunGeneration that failed to start for each
	// sandbox so unrelated World updates do not tight-loop retries.
	failedGen map[string]uint64
	// endedGen records the last RunGeneration whose run ended by itself
	// (failed or clean exit) so it stays stopped until a new start request.
	endedGen map[string]uint64
	// suspendedKeys records sandboxes intentionally stopped by Suspend so Resume
	// restarts them rather than treating them as dead-daemon orphans.
	suspendedKeys map[string]struct{}
	// suspended means that no sandbox may run. Guarded by mtx.
	suspended bool
	// runCtx is what the passes of Run use, and the sandboxes they start serve
	// under. It is nil before the first pass and after Suspend. Guarded by mtx.
	runCtx context.Context
	// endRunCtx cancels runCtx. Guarded by mtx.
	endRunCtx context.CancelFunc
	// wakeCh wakes Run when the local Worker declaration changes, a suspension
	// ends, or a run that ended needs another try to clean up.
	wakeCh chan struct{}

	// passMtx is held during a pass, so Suspend sees every sandbox that a pass
	// started.
	passMtx csync.Mutex
}

// New constructs a Reconciler for one Forge Worker.
func New(
	le *logrus.Entry,
	b bus.Bus,
	engine world.Engine,
	ws world.WorldState,
	peerID peer.ID,
	workerKey string,
	deviceKey string,
	registry *forge_sandbox.Registry,
	consent forge_sandbox.PolicyConsent,
) *Reconciler {
	le = le.WithField("component", "sandbox-reconciler")
	return &Reconciler{
		le:                    le,
		b:                     b,
		engine:                engine,
		ws:                    ws,
		peerID:                peerID,
		workerKey:             workerKey,
		registry:              registry,
		consent:               consent,
		virtualSessions:       sharedVirtualDisplayRegistry.Load(),
		displayAttachTimeout:  defaultAttachTimeout,
		displayAttachInterval: defaultAttachInterval,
		mounts:                NewMountResolver(le, ws, peerID),
		deviceKey:             deviceKey,
		active:                make(map[string]*managedSandbox),
		failedGen:             make(map[string]uint64),
		endedGen:              make(map[string]uint64),
		suspendedKeys:         make(map[string]struct{}),
		wakeCh:                make(chan struct{}, 1),
	}
}

// SetDeviceKey updates the hosting Device object key when the Worker's
// declaration changes.
func (r *Reconciler) SetDeviceKey(deviceKey string) {
	r.mtx.Lock()
	r.deviceKey = deviceKey
	r.mtx.Unlock()
}

// NotifyDeclarationChanged clears prior start-failure suppression and wakes
// Run so sandboxes waiting on updated backend consent reconcile immediately.
func (r *Reconciler) NotifyDeclarationChanged() {
	r.mtx.Lock()
	clear(r.failedGen)
	r.mtx.Unlock()
	r.wake()
}

// Suspend stops every sandbox and starts none until Resume. The World keeps
// what it says about them, so Resume runs them again. A sandbox that ends this
// way did not fail. It interrupts a pass that is starting a sandbox. After an
// error Run keeps trying to stop the sandboxes that the error names.
func (r *Reconciler) Suspend(ctx context.Context) error {
	// Refuse new starts and interrupt the running pass.
	r.mtx.Lock()
	r.suspended = true
	if r.endRunCtx != nil {
		r.endRunCtx()
		r.runCtx, r.endRunCtx = nil, nil
	}
	r.mtx.Unlock()

	// Wait for the pass to end, then stop what runs.
	release, err := r.passMtx.Lock(ctx)
	if err == nil {
		err = r.stopActive(ctx)
		release()
	}
	if err != nil {
		r.wake()
	}
	return err
}

// Resume lets sandboxes run again after Suspend.
func (r *Reconciler) Resume() {
	// Do nothing unless suspended.
	r.mtx.Lock()
	resumed := r.suspended
	r.suspended = false
	r.mtx.Unlock()
	if resumed {
		r.wake()
	}
}

// isSuspended reports whether no sandbox may run.
func (r *Reconciler) isSuspended() bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.suspended
}

// passContext returns the context of Run's next pass, which Suspend cancels.
// ctx is the context of Run.
func (r *Reconciler) passContext(ctx context.Context) context.Context {
	// Stop sandboxes under ctx itself while suspended.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if r.suspended {
		return ctx
	}

	// Share one context between passes, since a sandbox outlives its pass.
	if r.runCtx == nil {
		r.runCtx, r.endRunCtx = context.WithCancel(ctx)
	}
	return r.runCtx
}

// wake has Run start another pass.
func (r *Reconciler) wake() {
	select {
	case r.wakeCh <- struct{}{}:
	default:
	}
}

// Mounts returns the resolver that opens each sandbox's root and mounts.
func (r *Reconciler) Mounts() *MountResolver {
	return r.mounts
}

// SetSpaceID sets the Space shared object ID that owns the Worker's caches and
// whose readers may see published virtual displays.
func (r *Reconciler) SetSpaceID(spaceID string) {
	r.mounts.SetSpaceID(spaceID)
}

// currentSpaceID returns the bound Space shared object ID.
func (r *Reconciler) currentSpaceID() string {
	return r.mounts.currentSpaceID()
}

// currentDeviceKey returns the current hosting Device object key.
func (r *Reconciler) currentDeviceKey() string {
	r.mtx.Lock()
	key := r.deviceKey
	r.mtx.Unlock()
	return key
}

// Run watches the Space World for spacewave/sandbox changes and reconciles each
// sandbox until ctx cancels.
func (r *Reconciler) Run(ctx context.Context) {
	// Skip reconciliation when no host sandbox backends or engine are wired.
	if r == nil || r.registry == nil || r.engine == nil || r.ws == nil {
		return
	}
	var (
		lastSeqno uint64
		failures  uint
	)
	for {
		// Read the current World seqno and reconcile all spacewave/sandbox objects.
		passCtx := r.passContext(ctx)
		seqno, err := r.ReconcilePass(passCtx)
		if err != nil && passCtx.Err() == nil {
			r.le.WithError(err).Warn("reconcile spacewave/sandbox pass failed")
		}
		if seqno > lastSeqno {
			lastSeqno = seqno
		}

		// Retry a failed pass with backoff. The World may never change again, and
		// the pass may have been the one that stops a deleted sandbox.
		var retryAfter time.Duration
		if err != nil {
			retryAfter = min(time.Second<<min(failures, 6), time.Minute)
			failures++
		} else {
			failures = 0
		}

		// Block on the next World seqno advance, a Worker declaration update, or
		// the retry of a failed pass. A pass that could not read the seqno leaves
		// lastSeqno behind the World, so waiting for the next one would return at
		// once. Wait only for the retry or the declaration then. The World cannot
		// start a sandbox while suspended either.
		nextSeqno := lastSeqno + 1
		if (err != nil && seqno == 0) || r.isSuspended() {
			nextSeqno = 0
		}
		if !r.waitForNextPass(ctx, nextSeqno, retryAfter) {
			return
		}
	}
}

// waitForNextPass blocks until the World reaches nextSeqno, a declaration
// update arrives on wakeCh, a nonzero retryAfter elapses, or ctx is cancelled.
// A zero nextSeqno leaves the World out of the wait. It returns false when the
// reconciler must exit.
func (r *Reconciler) waitForNextPass(ctx context.Context, nextSeqno uint64, retryAfter time.Duration) bool {
	// Arm the retry of a failed pass; a nil channel never fires.
	var retryCh <-chan time.Time
	if retryAfter != 0 {
		//gostyle:timer backoff
		timer := time.NewTimer(retryAfter)
		defer timer.Stop()
		retryCh = timer.C
	}

	// Wait without the World when its seqno is unknown.
	if nextSeqno == 0 {
		select {
		case <-r.wakeCh:
		case <-retryCh:
		case <-ctx.Done():
		}
		return ctx.Err() == nil
	}

	// Cancel WaitSeqno early for a retry or a local Worker declaration update.
	waitCtx, cancelWait := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-r.wakeCh:
			cancelWait()
		case <-retryCh:
			cancelWait()
		case <-waitCtx.Done():
		}
	}()
	_, err := r.ws.WaitSeqno(waitCtx, nextSeqno)
	cancelWait()
	<-done
	if ctx.Err() != nil {
		return false
	}
	return err == nil || errors.Is(err, context.Canceled)
}

// Close stops every active managed sandbox, tears down its virtual display, and
// transitions each stopped sandbox out of BOOTING or RUNNING to DORMANT in the
// World so graceful shutdown leaves no sandbox stuck booting or running.
// The caller cancels Run and waits for it to return first, so that Close sees
// the instances a cancelled pass could not stop.
func (r *Reconciler) Close(ctx context.Context) {
	// Clear suspension state and stop every active sandbox runtime.
	if r == nil {
		return
	}
	r.mtx.Lock()
	clear(r.suspendedKeys)
	r.mtx.Unlock()
	stopped, err := r.stopActiveInstances(ctx)
	if err != nil {
		r.le.WithError(err).Warn("sandboxes left running")
	}

	// Transition each confirmed-stopped sandbox out of BOOTING or RUNNING.
	if r.engine == nil {
		return
	}
	for _, inst := range stopped {
		if inst == nil || inst.generation == 0 {
			continue
		}
		_ = r.recordObservation(
			ctx, inst.objectKey, inst.generation,
			s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT,
			inst.backendID, "", "", inst.withLostWrites(""),
		)
	}
}

// stopActive stops every active instance and returns an error that names those
// still running.
func (r *Reconciler) stopActive(ctx context.Context) error {
	_, err := r.stopActiveInstances(ctx)
	return err
}

// stopActiveInstances stops every active instance in parallel and returns the
// instances confirmed stopped alongside any errors for those still running.
func (r *Reconciler) stopActiveInstances(ctx context.Context) ([]*managedSandbox, error) {
	// List the active instances and remember suspended keys under the mutex.
	r.mtx.Lock()
	instances := slices.Collect(maps.Values(r.active))
	if r.suspended {
		for _, inst := range instances {
			r.suspendedKeys[inst.objectKey] = struct{}{}
		}
	}
	r.mtx.Unlock()

	// Stop them together, so the total wait is that of the slowest one.
	errs := make([]error, len(instances))
	var wg sync.WaitGroup
	for i, inst := range instances {
		wg.Go(func() { errs[i] = r.stopInstance(ctx, inst) })
	}
	wg.Wait()

	// Collect every instance confirmed stopped.
	stopped := make([]*managedSandbox, 0, len(instances))
	for i, inst := range instances {
		if errs[i] == nil {
			stopped = append(stopped, inst)
		}
	}
	return stopped, stderrors.Join(errs...)
}

// ReconcilePass reads every spacewave/sandbox object at the current World head,
// stops each running instance whose object was deleted, and drives any pending
// desired-state transition. A failed read stops nothing, since it does not show
// that an object is gone. An error means the pass must run again even if the
// World does not change. The returned seqno is 0 if the pass could not read it.
// While suspended, a pass reads nothing and only stops instances.
func (r *Reconciler) ReconcilePass(ctx context.Context) (uint64, error) {
	// Keep Suspend from looking for instances during the pass.
	release, err := r.passMtx.Lock(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	if r.isSuspended() {
		return 0, r.stopActive(ctx)
	}

	// Open a read transaction to snapshot all spacewave/sandbox objects.
	tx, err := r.engine.NewTransaction(ctx, false)
	if err != nil {
		return 0, err
	}
	seqno, seqErr := tx.GetSeqno(ctx)
	sandboxes, keys, err := world_types.ListCollectObjectsWithType[s4wave_sandbox.Sandbox](ctx, tx, s4wave_sandbox.SandboxTypeID)
	tx.Discard()
	if seqErr != nil {
		return 0, seqErr
	}
	if err != nil {
		return seqno, err
	}

	// Stop the instances of deleted objects first, which frees their capacity
	// and lets a new object under the same key start in this pass.
	stopErr := r.stopDeleted(ctx, keys, sandboxes)

	// Reconcile each sandbox whose desired state differs from observed state.
	for i, sb := range sandboxes {
		if sb == nil || i >= len(keys) {
			continue
		}
		if err := r.reconcileSandbox(ctx, keys[i], sb); err != nil && stopErr == nil {
			stopErr = err
		}
	}
	return seqno, stopErr
}

// stopDeleted stops every active instance whose object is absent from keys, or
// was replaced by an object created later under the same key. keys and
// sandboxes are the complete list one successful World read returned. An
// instance that does not stop stays active, so the next pass tries it again,
// and stopDeleted returns an error that names it. It costs one map entry per
// object and no World reads or writes.
func (r *Reconciler) stopDeleted(ctx context.Context, keys []string, sandboxes []*s4wave_sandbox.Sandbox) error {
	// Index the objects that exist.
	live := make(map[string]*s4wave_sandbox.Sandbox, len(keys))
	for i, key := range keys {
		var sb *s4wave_sandbox.Sandbox
		if i < len(sandboxes) {
			sb = sandboxes[i]
		}
		live[key] = sb
	}

	// Find the instances of deleted objects, and forget the start failures of
	// those objects.
	var deleted []*managedSandbox
	r.mtx.Lock()
	for key, inst := range r.active {
		sb, ok := live[key]
		if !ok || (sb != nil && !sb.GetCreatedAt().EqualVT(inst.createdAt)) {
			deleted = append(deleted, inst)
		}
	}
	for key := range r.failedGen {
		if _, ok := live[key]; !ok {
			delete(r.failedGen, key)
		}
	}
	for key := range r.endedGen {
		if _, ok := live[key]; !ok {
			delete(r.endedGen, key)
		}
	}
	for key := range r.suspendedKeys {
		if _, ok := live[key]; !ok {
			delete(r.suspendedKeys, key)
		}
	}
	r.mtx.Unlock()

	// Stop them outside the lock.
	var running []string
	for _, inst := range deleted {
		r.le.WithField("sandbox", inst.objectKey).Info("stopping sandbox whose object was deleted")
		if err := r.stopInstance(ctx, inst); err != nil {
			r.le.WithError(err).Warn("stop of deleted sandbox incomplete")
			running = append(running, inst.objectKey)
		}
	}
	if len(running) != 0 {
		return errors.Errorf("deleted sandboxes did not stop: %s", strings.Join(running, ", "))
	}
	return nil
}

// reconcileSandbox executes one desired-state transition for objKey when needed.
// It returns an error when a run did not stop, so another pass tries again.
func (r *Reconciler) reconcileSandbox(ctx context.Context, objKey string, sb *s4wave_sandbox.Sandbox) error {
	// Inspect desired vs observed state and active runtime tracking.
	desired := sb.GetDesiredState()
	observed := sb.GetObservedState()
	r.mtx.Lock()
	inst := r.active[objKey]
	ending := inst != nil && inst.ending
	r.mtx.Unlock()

	// Leave the object alone while the instance of a deleted object with the same
	// key still runs, so it cannot snapshot or adopt that instance's files.
	if inst != nil && !inst.createdAt.EqualVT(sb.GetCreatedAt()) {
		return nil
	}

	// Finish the end of a run before anything else uses its files. A stop request
	// does the same below and reports it.
	replaced := false
	if ending && desired != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT {
		var err error
		replaced, err = r.finishRun(ctx, sb, inst)
		if err != nil || !replaced {
			return err
		}
		inst = nil
	}

	// Reconcile orphaned BOOTING or RUNNING observations owned by a dead daemon
	// epoch on this Device before starting or attaching anything new.
	if inst == nil && !replaced &&
		r.isOrphanedLocalObservation(sb, observed) &&
		!r.isEndedGeneration(objKey, sb.GetRunGeneration()) &&
		!r.consumeSuspendedKey(objKey) &&
		desired != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT {
		return r.reapOrphanedObservation(ctx, objKey, sb)
	}

	// Dispatch the requested lifecycle transition.
	switch desired {
	case s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING:
		if inst != nil {
			return r.keepRunning(ctx, sb, inst)
		}
		if !r.isHostedByOtherDevice(sb, observed) &&
			!r.isFailedGeneration(objKey, observed, sb.GetRunGeneration()) &&
			!r.isEndedGeneration(objKey, sb.GetRunGeneration()) {
			r.startSandbox(ctx, objKey, sb)
		}
	case s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT:
		if inst != nil || observed != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT {
			return r.stopSandbox(ctx, objKey, sb, inst)
		}
	case s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_SNAPSHOTTING:
		if inst != nil {
			r.snapshotSandbox(ctx, objKey, sb, inst)
		}
	case s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING:
		if inst != nil ||
			(!r.isHostedByOtherDevice(sb, observed) &&
				!r.isFailedGeneration(objKey, observed, sb.GetRunGeneration()) &&
				!r.isEndedGeneration(objKey, sb.GetRunGeneration())) {
			return r.restoreSandbox(ctx, objKey, sb, inst)
		}
	}
	return nil
}

// startSandbox starts a dormant sandbox, attaches its virtual display when GUI
// is requested, and commits the RUNNING or FAILED observation.
func (r *Reconciler) startSandbox(ctx context.Context, objKey string, sb *s4wave_sandbox.Sandbox) {
	// Select a matching host backend without ever downgrading isolation.
	// On unpinned sandboxes in a multi-Worker Space, skip silently when this
	// host does not offer or approve the requested backend so a capable Worker
	// can claim it without another Worker overwriting observed_state=FAILED.
	rt, caps, err := r.registry.Select(ctx, sb.GetSpec(), r.consent, "")
	if err != nil {
		if r.isUnsupportedHostBackend(sb, err) {
			return
		}
		r.recordFailedGeneration(objKey, sb.GetRunGeneration())
		r.commitObservation(
			ctx, objKey, sb.GetRunGeneration(),
			s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED,
			"", "", "", err.Error(),
		)
		return
	}
	gen := sb.GetRunGeneration() + 1
	backendID := caps.GetBackendId()
	runtimeID := sanitizeSandboxRuntimeID(objKey, gen)

	// Open the root, the UnixFS mounts and this Worker's caches before claiming
	// the run, since another Worker may accept what this Device's policy refuses.
	cursors, err := r.resolveCursors(ctx, sb.GetSpec())
	if err != nil {
		if r.isUnsupportedHostBackend(sb, err) {
			r.logRefusedMounts(objKey, sb.GetRunGeneration(), err)
			return
		}
		r.recordFailedGeneration(objKey, gen)
		r.commitObservation(
			ctx, objKey, gen,
			s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED,
			backendID, "", "", err.Error(),
		)
		return
	}
	r.commitObservation(
		ctx, objKey, gen,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING,
		backendID, "", "", "",
	)

	// Launch the runtime with what was opened.
	startReq := &forge_sandbox.StartRequest{
		RuntimeID:  runtimeID,
		Generation: gen,
		SpaceID:    r.currentSpaceID(),
		Spec:       sb.GetSpec(),
	}
	cursors.apply(startReq)
	res, err := rt.Start(ctx, startReq)
	if err != nil {
		cursors.release()
		if ctx.Err() != nil {
			r.recordInterruptedStart(objKey)
			return
		}
		r.recordFailedGeneration(objKey, gen)
		r.commitObservation(
			ctx, objKey, gen,
			s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED,
			backendID, "", "", err.Error(),
		)
		return
	}
	r.clearFailedGeneration(objKey)
	r.clearEndedGeneration(objKey)
	r.registerRunningInstance(ctx, objKey, sb, rt, backendID, runtimeID, gen, sb.GetActiveCheckpointKey(), res, cursors)
}

// logRefusedMounts warns once per run generation that this Device's policy keeps
// it from starting objKey, which stays unclaimed.
func (r *Reconciler) logRefusedMounts(objKey string, gen uint64, err error) {
	// Remember the refusal, which a later pass over the same generation repeats.
	r.mtx.Lock()
	refusedAt, ok := r.failedGen[objKey]
	r.failedGen[objKey] = gen
	r.mtx.Unlock()
	if ok && refusedAt == gen {
		return
	}
	r.le.WithError(err).WithField("sandbox", objKey).Warn("leaving sandbox to another Worker")
}

// isFailedGeneration reports whether objKey already failed to start at gen
// during this reconciler's lifetime, preventing tight-loop retries until a
// new SetSandboxStateOp advances RunGeneration.
func (r *Reconciler) isFailedGeneration(
	objKey string,
	observed s4wave_sandbox.SandboxLifecycleState,
	gen uint64,
) bool {
	// Only suppress retries when the World currently reports FAILED for this gen.
	if observed != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED {
		return false
	}
	r.mtx.Lock()
	failedAt, ok := r.failedGen[objKey]
	r.mtx.Unlock()
	return ok && failedAt == gen
}

// recordFailedGeneration remembers that objKey failed to start at gen.
func (r *Reconciler) recordFailedGeneration(objKey string, gen uint64) {
	r.mtx.Lock()
	r.failedGen[objKey] = gen
	r.mtx.Unlock()
}

// clearFailedGeneration clears any recorded start failure for objKey.
func (r *Reconciler) clearFailedGeneration(objKey string) {
	r.mtx.Lock()
	delete(r.failedGen, objKey)
	r.mtx.Unlock()
}

// isEndedGeneration reports whether objKey's run at gen already ended by itself.
func (r *Reconciler) isEndedGeneration(objKey string, gen uint64) bool {
	r.mtx.Lock()
	endedAt, ok := r.endedGen[objKey]
	r.mtx.Unlock()
	return ok && endedAt == gen
}

// recordEndedGeneration remembers that objKey's run at gen ended by itself.
func (r *Reconciler) recordEndedGeneration(objKey string, gen uint64) {
	r.mtx.Lock()
	r.endedGen[objKey] = gen
	r.mtx.Unlock()
}

// clearEndedGeneration clears any recorded ended run for objKey.
func (r *Reconciler) clearEndedGeneration(objKey string) {
	r.mtx.Lock()
	delete(r.endedGen, objKey)
	r.mtx.Unlock()
}

// isHostedByOtherDevice reports whether a different Device boots or runs sb, so
// other Workers in the Space neither boot a duplicate nor report it stopped.
func (r *Reconciler) isHostedByOtherDevice(
	sb *s4wave_sandbox.Sandbox,
	observed s4wave_sandbox.SandboxLifecycleState,
) bool {
	// Only defer when another Device is explicitly recorded as hosting the live run.
	owner := sb.GetDeviceKey()
	self := r.currentDeviceKey()
	return isLiveObservedState(observed) && owner != "" && self != "" && owner != self
}

// isOrphanedLocalObservation reports whether sb claims an active runtime phase
// (BOOTING, RUNNING, SNAPSHOTTING, or RESTORING) on this Device while this
// Reconciler tracks no active instance for it.
func (r *Reconciler) isOrphanedLocalObservation(
	sb *s4wave_sandbox.Sandbox,
	observed s4wave_sandbox.SandboxLifecycleState,
) bool {
	owner := sb.GetDeviceKey()
	self := r.currentDeviceKey()
	return isLiveObservedState(observed) && owner != "" && self != "" && owner == self
}

// isLiveObservedState reports whether observed represents a lifecycle phase
// where a backend runtime may be live on its hosting Device.
func isLiveObservedState(observed s4wave_sandbox.SandboxLifecycleState) bool {
	switch observed {
	case s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_SNAPSHOTTING,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING:
		return true
	default:
		return false
	}
}

// consumeSuspendedKey reports whether Suspend stopped objKey or a cancelled pass
// was starting it, and clears its marker so the next pass restarts it once.
func (r *Reconciler) consumeSuspendedKey(objKey string) bool {
	// Consume the suspended marker under mtx so Resume restarts it once.
	r.mtx.Lock()
	_, ok := r.suspendedKeys[objKey]
	if ok {
		delete(r.suspendedKeys, objKey)
	}
	r.mtx.Unlock()
	return ok
}

// recordInterruptedStart remembers that a cancelled pass was starting objKey, so
// the next pass starts it again. Its BOOTING or RESTORING record would otherwise
// pass for one that a dead daemon left.
func (r *Reconciler) recordInterruptedStart(objKey string) {
	r.mtx.Lock()
	r.suspendedKeys[objKey] = struct{}{}
	r.mtx.Unlock()
}

// isRuntimeLive reports whether runtimeID is still the live, non-ending active
// instance for objKey on this Reconciler.
func (r *Reconciler) isRuntimeLive(objKey, runtimeID string) bool {
	// Check active tracking and ending state under mtx.
	r.mtx.Lock()
	inst := r.active[objKey]
	live := inst != nil && inst.runtimeID == runtimeID && !inst.ending && !r.suspended
	r.mtx.Unlock()
	return live
}

// isUnsupportedHostBackend reports whether err indicates this host cannot run
// sb because the requested backend is unavailable, unregistered, short of the
// spec's isolation, network, or hardware requirements, or denied by local
// Worker policy, and this Device does not hold sb's current run.
//
// device_key names the last Device to record an observation, including a
// FAILED one, and a boot request keeps it. Holding the run therefore requires
// a non-FAILED observation from this Device: a Device whose run failed does
// not keep the sandbox, so after the next boot request a capable Worker can
// claim it instead of the failed host refusing it again.
func (r *Reconciler) isUnsupportedHostBackend(sb *s4wave_sandbox.Sandbox, err error) bool {
	// Report FAILED only for a run this Device holds; otherwise let a capable
	// Worker in the Space claim the sandbox.
	if owner := sb.GetDeviceKey(); owner != "" && owner == r.currentDeviceKey() &&
		sb.GetObservedState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED {
		return false
	}
	return errors.Is(err, forge_sandbox.ErrPolicyDenied) ||
		errors.Is(err, forge_sandbox.ErrBackendUnavailable) ||
		errors.Is(err, forge_sandbox.ErrBackendNotFound) ||
		errors.Is(err, forge_sandbox.ErrIsolationFloorUnmet) ||
		errors.Is(err, forge_sandbox.ErrNetworkModeUnsupported) ||
		errors.Is(err, forge_sandbox.ErrCapabilitiesUnmet)
}

// restoreSandbox restores a sandbox from its active checkpoint, failing closed
// to ABI_MISMATCH when the checkpoint backend ABI differs from this host. It
// returns an error, and restores nothing, when the current run does not stop.
func (r *Reconciler) restoreSandbox(ctx context.Context, objKey string, sb *s4wave_sandbox.Sandbox, existing *managedSandbox) error {
	// Stop any currently running instance before restoring from checkpoint.
	if err := r.stopInstance(ctx, existing); err != nil {
		return err
	}

	// Select a matching backend and resolve the checkpoint key to restore.
	rt, caps, err := r.registry.Select(ctx, sb.GetSpec(), r.consent, "")
	if err != nil {
		if r.isUnsupportedHostBackend(sb, err) {
			return nil
		}
		r.recordFailedGeneration(objKey, sb.GetRunGeneration())
		r.commitObservation(
			ctx, objKey, sb.GetRunGeneration(),
			s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED,
			"", "", "", err.Error(),
		)
		return nil
	}
	gen := sb.GetRunGeneration() + 1
	backendID := caps.GetBackendId()
	runtimeID := sanitizeSandboxRuntimeID(objKey, gen)
	checkpointKey := cmp.Or(strings.TrimSpace(sb.GetActiveCheckpointKey()), strings.TrimSpace(sb.GetSpec().GetCheckpointBase()))

	// Open the root and UnixFS mount cursors this run reads, and its caches.
	cursors, err := r.resolveCursors(ctx, sb.GetSpec())
	if err != nil {
		if r.isUnsupportedHostBackend(sb, err) {
			r.logRefusedMounts(objKey, sb.GetRunGeneration(), err)
			return nil
		}
		r.recordFailedGeneration(objKey, gen)
		r.commitObservation(
			ctx, objKey, gen,
			s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED,
			backendID, checkpointKey, "", err.Error(),
		)
		return nil
	}

	// Claim the restoring run generation in the World before launching so a
	// mid-restore daemon crash leaves durable ownership for orphan recovery.
	r.commitObservation(
		ctx, objKey, gen,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING,
		backendID, checkpointKey, "", "",
	)

	// Restore the runtime from checkpoint with strict ABI checking.
	startReq := &forge_sandbox.StartRequest{
		RuntimeID:  runtimeID,
		Generation: gen,
		SpaceID:    r.currentSpaceID(),
		Spec:       sb.GetSpec(),
	}
	cursors.apply(startReq)
	res, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		Start:         startReq,
		CheckpointKey: checkpointKey,
	})
	if err != nil {
		cursors.release()
		if ctx.Err() != nil {
			r.recordInterruptedStart(objKey)
			return nil
		}
		r.recordFailedGeneration(objKey, gen)
		state := s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED
		if errors.Is(err, forge_sandbox.ErrAbiMismatch) {
			state = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_ABI_MISMATCH
		}
		r.commitObservation(ctx, objKey, gen, state, backendID, checkpointKey, "", err.Error())
		return nil
	}

	// Clear prior failure markers and register the restored running instance.
	r.clearFailedGeneration(objKey)
	r.clearEndedGeneration(objKey)
	r.registerRunningInstance(ctx, objKey, sb, rt, backendID, runtimeID, gen, checkpointKey, res, cursors)
	return nil
}

// registerRunningInstance tracks the live instance, watches for guest exit so
// display attachment aborts immediately on crash, attaches any GUI virtual
// display, publishes stream handlers, and commits RUNNING while still live.
func (r *Reconciler) registerRunningInstance(
	ctx context.Context,
	objKey string,
	sb *s4wave_sandbox.Sandbox,
	rt forge_sandbox.SandboxRuntime,
	backendID, runtimeID string,
	gen uint64,
	checkpointKey string,
	res *forge_sandbox.StartResult,
	cursors *sandboxCursors,
) {
	// Create the instance contexts and register tracking before attaching display.
	watchCtx, stopWatch := context.WithCancel(context.WithoutCancel(ctx))
	attachCtx, cancelAttach := context.WithCancel(ctx)
	defer cancelAttach()
	bootDone := make(chan struct{})
	defer close(bootDone)
	inst := &managedSandbox{
		objectKey:  objKey,
		createdAt:  sb.GetCreatedAt(),
		runtimeID:  runtimeID,
		backendID:  backendID,
		runtime:    rt,
		generation: gen,
		stopWatch:  stopWatch,
		cursors:    cursors,
	}

	// Track the instance, so that whatever ends this pass can stop it.
	r.mtx.Lock()
	r.active[objKey] = inst
	r.mtx.Unlock()

	// Stop the new runtime at once if the pass was cancelled. One that does not
	// confirm the stop stays tracked and keeps its cursors, so Suspend, Close or
	// the next pass stops it again.
	if ctx.Err() != nil {
		r.recordInterruptedStart(objKey)
		if err := r.stopInstance(context.WithoutCancel(ctx), inst); err != nil {
			r.le.WithError(err).Warn("sandbox of a cancelled pass left running")
		}
		return
	}

	// Watch for the exit, so a guest crash cancels attachDisplay at once without
	// cycling dead CIDs.
	if res != nil && res.Wait != nil {
		go r.watchExit(watchCtx, inst, res.Wait, cancelAttach, bootDone)
	}

	// Attach a virtual display when the SandboxSpec requests headless Wayland GUI.
	var (
		displayCapID   string
		displayObjKey  string
		releaseDisplay func()
		closeAttach    func() error
	)
	if sb.GetSpec().GetCapabilities().GetGuiWayland() {
		displayCapID, displayObjKey, releaseDisplay, closeAttach = r.attachDisplay(attachCtx, objKey, sb.GetName(), rt, runtimeID)
	}

	// Verify the instance is still live and unstopped before binding handlers.
	releaseStop, err := inst.stopMtx.Lock(context.WithoutCancel(ctx))
	if err != nil {
		releaseDisplayResources(releaseDisplay, closeAttach)
		return
	}
	if inst.stopped || ctx.Err() != nil || !r.isRuntimeLive(objKey, runtimeID) {
		releaseStop()
		releaseDisplayResources(releaseDisplay, closeAttach)
		return
	}

	// Bind display, terminal, command, and guest stream handlers onto inst.
	inst.displayCapID = displayCapID
	inst.displayObjKey = displayObjKey
	inst.releaseDisplay = releaseDisplay
	inst.closeAttach = closeAttach
	inst.releaseTerminal = startSandboxTerminalHandler(ctx, r.le, r.b, r.peerID, r.currentSpaceID(), objKey, rt, runtimeID)
	inst.releaseCommands = startSandboxCommandHandler(
		ctx, r.le, r.b, r.peerID, r.currentSpaceID(), objKey, r.newGuestAttacher(objKey, rt, runtimeID),
		func(ctx context.Context, rev uint64) error {
			return cursors.waitWorldRevision(ctx, r.ws, rev)
		},
	)
	inst.releaseGuest = startSandboxGuestHandler(ctx, r.le, r.b, r.peerID, r.currentSpaceID(), objKey, r.newGuestAttacher(objKey, rt, runtimeID))
	releaseStop()

	// Commit RUNNING before bootDone closes so watchExit never races ahead of it.
	r.commitObservation(
		ctx, objKey, gen,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING,
		backendID, checkpointKey, displayObjKey, "",
	)
}

// releaseDisplayResources tears down a newly created display attachment that
// could not be bound to a live instance.
func releaseDisplayResources(releaseDisplay func(), closeAttach func() error) {
	if releaseDisplay != nil {
		releaseDisplay()
	}
	if closeAttach != nil {
		_ = closeAttach()
	}
}

// newGuestAttacher returns the live-gated attacher for one running instance.
func (r *Reconciler) newGuestAttacher(objKey string, rt forge_sandbox.SandboxRuntime, runtimeID string) *guestAttacher {
	return &guestAttacher{
		rt:        rt,
		runtimeID: runtimeID,
		timeout:   r.displayAttachTimeout,
		interval:  r.displayAttachInterval,
		isLive:    func() bool { return r.isRuntimeLive(objKey, runtimeID) },
	}
}

// attachDisplay opens ATTACHMENT_KIND_DISPLAY on rt, binds its DisplaySession
// into SessionRegistry, starts the media/display controller, and ensures a
// spacewave/display World object exists. It retries transient dial failures
// while a freshly booted VM finishes bringing up GuestBridge.
func (r *Reconciler) attachDisplay(
	ctx context.Context,
	objKey, name string,
	rt forge_sandbox.SandboxRuntime,
	runtimeID string,
) (string, string, func(), func() error) {
	// Open the GuestBridge-backed display attachment, retrying across the
	// guest boot window until GuestBridge binds its vsock listener.
	sess, err := r.newGuestAttacher(objKey, rt, runtimeID).attach(ctx, &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY,
		Name: objKey,
	})
	if err != nil {
		if ctx.Err() == nil && r.isRuntimeLive(objKey, runtimeID) {
			r.le.WithError(err).WithField("sandbox", objKey).Warn("attach sandbox virtual display failed")
		}
		return "", "", nil, nil
	}
	if sess.DisplaySession == nil || r.virtualSessions == nil {
		return "", "", nil, sess.CloseAttachment
	}

	// Register the virtual display session under a generation-independent
	// capability ID so stop/boot and restore preserve the linked Display object.
	capID := sandboxDisplayCapabilityID(objKey)
	r.virtualSessions.Register(capID, sess.DisplaySession)
	protocolID, ctrlRelease, err := startVirtualDisplayController(ctx, r.le, r.b, r.peerID, r.currentSpaceID(), r.virtualSessions, capID)
	if err != nil {
		r.virtualSessions.Unregister(capID)
		r.le.WithError(err).WithField("sandbox", objKey).Warn("start virtual display controller failed")
		return "", "", nil, sess.CloseAttachment
	}

	// Publish the display capability on the hosting Device object so viewers
	// resolve its control protocol and availability.
	deviceKey := r.currentDeviceKey()
	displayName := strings.TrimSpace(name)
	if displayName == "" {
		displayName = objKey
	}
	if deviceKey != "" && protocolID != "" {
		r.publishDeviceDisplayCapability(ctx, deviceKey, capID, displayName+" Display", protocolID)
	}
	release := func() {
		if deviceKey != "" {
			r.unpublishDeviceDisplayCapability(context.WithoutCancel(ctx), deviceKey, capID)
		}
		if ctrlRelease != nil {
			ctrlRelease()
		}
		r.virtualSessions.Unregister(capID)
	}

	// Publish a linked spacewave/display World object for SandboxViewer.
	displayObjKey := r.ensureDisplayObject(ctx, objKey, name, capID)
	return capID, displayObjKey, release, sess.CloseAttachment
}

// publishDeviceDisplayCapability publishes a selectable display capability on
// the hosting Device object so DisplayResource viewers can connect.
func (r *Reconciler) publishDeviceDisplayCapability(
	ctx context.Context,
	deviceKey, capID, label, protocolID string,
) {
	// Construct the selectable DeviceCapability entry for this virtual display.
	cap := &s4wave_device.DeviceCapability{
		Id:    capID,
		Kind:  s4wave_device.DeviceCapabilityKindDisplay,
		Label: label,
		State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
		Link:  &s4wave_device.DeviceCapabilityLink{ProtocolId: protocolID},
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: capID,
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
	}
	r.updateDeviceDisplayCapability(ctx, deviceKey, capID, cap)
}

// unpublishDeviceDisplayCapability removes a sandbox display capability from
// the hosting Device object when the sandbox stops.
func (r *Reconciler) unpublishDeviceDisplayCapability(ctx context.Context, deviceKey, capID string) {
	r.updateDeviceDisplayCapability(ctx, deviceKey, capID, nil)
}

// updateDeviceDisplayCapability upserts or removes capID in the hosting
// Device object's Capabilities list. Non-Flowgraph capability IDs are
// preserved across Flowgraph reconciliation passes.
func (r *Reconciler) updateDeviceDisplayCapability(
	ctx context.Context,
	deviceKey, capID string,
	replacement *s4wave_device.DeviceCapability,
) {
	// Open a write transaction and load the hosting Device object.
	tx, err := r.engine.NewTransaction(ctx, true)
	if err != nil {
		r.le.WithError(err).WithField("device", deviceKey).Warn("open tx for device display capability failed")
		return
	}
	defer tx.Discard()
	obj, exists, err := tx.GetObject(ctx, deviceKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists {
		if err != nil {
			r.le.WithError(err).WithField("device", deviceKey).Warn("load device for display capability failed")
		}
		return
	}

	// Read the current Device state and compute the updated Capabilities list.
	var current *s4wave_device.Device
	if _, _, err := world.AccessObjectState(ctx, obj, false, func(cursor *block.Cursor) error {
		var decErr error
		current, decErr = block.UnmarshalBlock[s4wave_device.Device](ctx, cursor)
		return decErr
	}); err != nil {
		r.le.WithError(err).WithField("device", deviceKey).Warn("decode device for display capability failed")
		return
	}
	nextCaps := slices.DeleteFunc(slices.Clone(current.GetCapabilities()), func(c *s4wave_device.DeviceCapability) bool {
		return c.GetId() == capID
	})
	if replacement != nil {
		nextCaps = append(nextCaps, replacement)
	}
	if slices.EqualFunc(nextCaps, current.GetCapabilities(), (*s4wave_device.DeviceCapability).EqualVT) {
		return
	}

	// Write the updated Device block and commit the transaction.
	next := current.CloneVT()
	next.Capabilities = nextCaps
	next.UpdatedAt = timestamp.New(time.Now().UTC())
	if err := next.Validate(); err != nil {
		r.le.WithError(err).WithField("device", deviceKey).Warn("validate device display capability failed")
		return
	}
	if _, _, err := world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		return nil
	}); err != nil {
		r.le.WithError(err).WithField("device", deviceKey).Warn("write device display capability failed")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		r.le.WithError(err).WithField("device", deviceKey).Warn("commit device display capability failed")
	}
}

// ensureDisplayObject creates the linked spacewave/display World object when absent.
func (r *Reconciler) ensureDisplayObject(ctx context.Context, objKey, name, capID string) string {
	// Skip display publication when no hosting Device key is bound.
	deviceKey := r.currentDeviceKey()
	if deviceKey == "" {
		return ""
	}
	candidateKey := objKey + "/display"
	existingObj, exists, getErr := r.ws.GetObject(ctx, candidateKey)
	world.ReleaseObjectState(existingObj)
	if getErr == nil && exists {
		return candidateKey
	}

	// Create the spacewave/display World object referencing this Device capability.
	displayName := strings.TrimSpace(name)
	if displayName == "" {
		displayName = objKey
	}
	op := &s4wave_display.CreateDisplayOp{
		ObjectKey:       candidateKey,
		Name:            displayName + " Display",
		DeviceObjectKey: deviceKey,
		CapabilityId:    capID,
		Timestamp:       timestamp.New(time.Now().UTC()),
	}
	if _, _, opErr := world.NewEngineWorldState(r.engine, true).ApplyWorldOp(ctx, op, r.peerID); opErr != nil {
		r.le.WithError(opErr).WithField("sandbox", objKey).Warn("create sandbox display object failed")
		return ""
	}
	return candidateKey
}

// snapshotSandbox captures a content-addressed checkpoint and records its key.
func (r *Reconciler) snapshotSandbox(ctx context.Context, objKey string, sb *s4wave_sandbox.Sandbox, inst *managedSandbox) {
	// Capture the checkpoint through the active SandboxRuntime.
	snapRes, err := inst.runtime.Snapshot(ctx, inst.runtimeID)
	if err != nil {
		r.le.WithError(err).WithField("sandbox", objKey).Warn("snapshot sandbox failed")
		r.commitObservation(
			ctx, objKey, inst.generation,
			s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING,
			inst.backendID, sb.GetActiveCheckpointKey(), inst.displayObjKey, err.Error(),
		)
		return
	}
	r.commitObservation(
		ctx, objKey, inst.generation,
		s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING,
		inst.backendID, snapRes.CheckpointKey, inst.displayObjKey, "",
	)
}

// commitObservation applies RecordSandboxObservationOp for objKey and logs a
// failure.
func (r *Reconciler) commitObservation(
	ctx context.Context,
	objKey string,
	gen uint64,
	observed s4wave_sandbox.SandboxLifecycleState,
	backendID, checkpointKey, displayObjKey, errMsg string,
) {
	err := r.recordObservation(ctx, objKey, gen, observed, backendID, checkpointKey, displayObjKey, errMsg)
	if err != nil && ctx.Err() == nil {
		r.le.WithError(err).WithField("sandbox", objKey).Warn("commit sandbox observation failed")
	}
}

// recordObservation applies RecordSandboxObservationOp for objKey.
func (r *Reconciler) recordObservation(
	ctx context.Context,
	objKey string,
	gen uint64,
	observed s4wave_sandbox.SandboxLifecycleState,
	backendID, checkpointKey, displayObjKey, errMsg string,
) error {
	// Populate the observation op and commit it to the Space World.
	op := s4wave_sandbox.NewRecordSandboxObservationOp(objKey, gen, observed, time.Now().UTC())
	op.BackendId = backendID
	op.DeviceKey = r.currentDeviceKey()
	op.ActiveCheckpointKey = checkpointKey
	op.DisplayObjectKey = displayObjKey
	op.ErrorMessage = errMsg
	_, _, err := world.NewEngineWorldState(r.engine, true).ApplyWorldOp(ctx, op, r.peerID)
	return err
}

// sandboxDisplayCapabilityID returns the deterministic Device display
// capability ID for objKey.
func sandboxDisplayCapabilityID(objKey string) string {
	return "sandbox-display-" + sanitizeSandboxRuntimeID(objKey, 0)
}

// sanitizeSandboxRuntimeID builds a deterministic, filename-safe runtime ID for
// one sandbox object key and generation.
func sanitizeSandboxRuntimeID(objKey string, gen uint64) string {
	// Sanitize objectKey characters into a safe runtime ID prefix.
	var b strings.Builder
	b.Grow(len(objKey) + 16)
	for _, r := range objKey {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	b.WriteString("-g")

	// Append generation digits in base 10.
	var digits [20]byte
	i := len(digits)
	if gen == 0 {
		i--
		digits[i] = '0'
	}
	for gen > 0 {
		i--
		digits[i] = byte('0' + gen%10)
		gen /= 10
	}
	b.Write(digits[i:])
	return b.String()
}
