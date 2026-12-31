//go:build !tinygo

package forge_worker_runtime

import (
	"context"
	stderrors "errors"
	"maps"
	"path"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// ErrWorkerStopPending reports a durable pending stop whose owner claim must
// keep renewing until the runtime stop confirms.
var ErrWorkerStopPending = errors.New("Worker runtime stop remains pending")

// ErrWorkerStopDenied reports that the Worker admits work, but holds the
// capacity of runtimes it must not stop until its operator changes it.
var ErrWorkerStopDenied = errors.New("Worker holds the capacity of runtimes it cannot stop")

// WorkerAdmission owns one Worker's World capacity claim and Docker reservations.
type WorkerAdmission struct {
	// admission owns the durable capacity and reservation state.
	admission *forge_runtime.WorldRuntimeAdmission
	// engine reads Execution placement before reserving capacity.
	engine world.Engine
	// workerKey identifies the Worker served by this plugin resource.
	workerKey string
	// peerID is the authenticated Device peer serving this Worker resource.
	peerID peer.ID
	// claimID identifies this Worker execution lifetime.
	claimID string

	// launchMtx serializes Docker launch with declaration drain and close.
	launchMtx sync.Mutex
	// mtx guards the claim and admission fence without covering Docker create.
	mtx sync.Mutex
	// ref is the current Device and invocation claim.
	ref forge_runtime.WorkerClaimRef
	// epoch is the current durable owner epoch.
	epoch uint64
	// active permits new Docker reservations.
	active bool
	// changed closes and is replaced whenever active changes.
	changed chan struct{}
	// unstopped maps each reservation whose release did not confirm the stop of
	// its runtime to the generation to stop. Renew tries these stops again.
	unstopped map[string]uint64
	// declaration is the last declaration to restore after pending stops finish.
	declaration *s4wave_device.ForgeWorkerDeclaration
	// sandboxRegistry probes active s4fs-ns or kvm-qemu runtimes to advertise
	// sandboxed plugin-build capability in WorkerCapacity.Backends.
	sandboxRegistry *forge_sandbox.Registry
	// renewInterval overrides the default lease renewal period when positive.
	renewInterval time.Duration
	// renewTick supplies a deterministic renewal clock in tests when non-nil.
	renewTick <-chan time.Time
	// afterRenew is an optional test hook invoked after each renewal attempt.
	afterRenew func(error)
}

// SetRenewInterval overrides the periodic lease renewal interval used by
// StartRenewing. A non-positive duration restores the default interval.
func (w *WorkerAdmission) SetRenewInterval(interval time.Duration) {
	w.mtx.Lock()
	w.renewInterval = interval
	w.mtx.Unlock()
}

// SetSandboxRegistry binds the host sandbox registry so WorkerAdmission
// advertises CapabilityPluginBuildSandbox when an approved s4fs-ns or kvm-qemu
// runtime is host-ready.
func (w *WorkerAdmission) SetSandboxRegistry(registry *forge_sandbox.Registry) {
	w.mtx.Lock()
	w.sandboxRegistry = registry
	w.mtx.Unlock()
}

// observedBackends returns the backend list observed in WorkerCapacity for
// declared. It always strips any spoofed CapabilityPluginBuildSandbox token
// from declared and appends it only when the bound sandbox registry confirms a
// host-ready approved s4fs-ns or kvm-qemu runtime.
func (w *WorkerAdmission) observedBackends(ctx context.Context, declared []string) []string {
	// Strip derived capability tokens before probing live sandbox readiness.
	out := make([]string, 0, len(declared)+1)
	for _, backend := range declared {
		if backend == forge_sandbox.CapabilityPluginBuildSandbox {
			continue
		}
		out = append(out, backend)
	}
	if w.sandboxRegistry == nil || !w.sandboxRegistry.SupportsPluginBuild(ctx, out) {
		return out
	}
	out = append(out, forge_sandbox.CapabilityPluginBuildSandbox)
	slices.Sort(out)
	return out
}

// NewWorkerAdmission constructs one Worker admission with a Docker stopper.
func NewWorkerAdmission(eng world.Engine, workerKey string, peerID peer.ID, claimID string, stopper forge_runtime.RuntimeStopper) *WorkerAdmission {
	return &WorkerAdmission{
		admission: forge_runtime.NewWorldRuntimeAdmission(eng, stopper, 0, 0),
		engine:    eng,
		workerKey: workerKey,
		peerID:    peerID,
		claimID:   claimID,
		changed:   make(chan struct{}),
		unstopped: make(map[string]uint64),
	}
}

// ApplyDeclaration claims and observes this Worker or drains it when the
// declaration is nil or references another Worker. It returns
// ErrWorkerStopDenied once the Worker admits work while it holds the capacity
// of runtimes it must not stop.
func (w *WorkerAdmission) ApplyDeclaration(ctx context.Context, deviceKey string, declared *s4wave_device.ForgeWorkerDeclaration) error {
	// Fence new Worker reservations before changing the declaration.
	w.mtx.Lock()
	w.setActive(false)
	w.mtx.Unlock()

	// Serialize the declaration transition with Docker launches and claim
	// changes. A renewal that held launchMtx may have reopened admission.
	w.launchMtx.Lock()
	defer w.launchMtx.Unlock()
	w.mtx.Lock()
	defer w.mtx.Unlock()
	w.setActive(false)

	// Resolve the enrolled Device identity required by the Worker claim.
	if deviceKey == "" {
		deviceKey = w.ref.DeviceObjectKey
	}
	if deviceKey == "" && declared == nil {
		return nil
	}
	if deviceKey == "" {
		return errors.New("enrolled Device identity is required for Worker capacity")
	}

	// Retain the Worker claim reference, previous backends, and requested
	// declaration.
	firstClaim := w.epoch == 0
	var prevBackends []string
	if w.declaration != nil {
		prevBackends = slices.Clone(w.declaration.GetBackends())
	}
	w.ref = forge_runtime.WorkerClaimRef{DeviceObjectKey: deviceKey, ClaimID: w.claimID}
	w.declaration = nil
	if declared != nil {
		w.declaration = declared.CloneVT()
	}

	// Reclaim the durable record before either observing or draining it.
	if declared == nil || declared.GetWorkerObjectKey() != w.workerKey {
		if _, err := w.admission.LookupWorkerCapacityAdmission(ctx, w.workerKey); errors.Is(err, forge_runtime.ErrWorkerNotObserved) {
			return nil
		} else if err != nil {
			return err
		}
	}
	capacity, err := w.admission.ClaimWorkerCapacity(ctx, w.workerKey, w.ref)
	if err != nil {
		return err
	}
	w.epoch = capacity.OwnerEpoch

	// Stop the runtimes that an interrupted drain or an earlier execution left.
	// A denied stop keeps only its own capacity.
	var denied error
	if capacity.OwnerState == forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_DRAINING {
		if denied, err = w.stopReservations(ctx); err != nil {
			return err
		}
	}
	if firstClaim && declared != nil && declared.GetWorkerObjectKey() == w.workerKey {
		if _, err := w.admission.BeginDrainCapacity(ctx, w.workerKey, w.ref, w.epoch); err != nil {
			return err
		}
		if denied, err = w.stopReservations(ctx); err != nil {
			return err
		}
	}

	// Compute the effective observed backends for this host and declaration.
	var effectiveBackends []string
	if declared != nil && declared.GetWorkerObjectKey() == w.workerKey {
		effectiveBackends = w.observedBackends(ctx, declared.GetBackends())
	}

	// Any backend removed from the prior declaration or observed capacity must
	// stop existing custody before the remaining declaration can reopen
	// admission.
	if declared != nil && declared.GetWorkerObjectKey() == w.workerKey &&
		(hasRemovedBackend(prevBackends, declared.GetBackends()) || hasRemovedBackend(capacity.GetBackends(), effectiveBackends)) {
		if _, err := w.admission.BeginDrainCapacity(ctx, w.workerKey, w.ref, w.epoch); err != nil {
			return err
		}
		if denied, err = w.stopReservations(ctx); err != nil {
			return err
		}
	}

	// An absent or retargeted declaration must stop every persisted runtime.
	if declared == nil || declared.GetWorkerObjectKey() != w.workerKey {
		ref, epoch := w.ref, w.epoch
		w.mtx.Unlock()
		err := w.drain(ctx, ref, epoch)
		w.mtx.Lock()
		if err != nil {
			return errors.Wrap(ErrWorkerStopPending, err.Error())
		}
		w.epoch = 0
		return nil
	}

	// Observe the new Worker capacity and stop reservations if the capacity
	// remains draining.
	capacity, err = w.admission.ObserveWorker(ctx, w.workerKey, w.ref, w.epoch,
		declared.GetMilliCpu(), declared.GetMemoryBytes(), effectiveBackends, declared.GetCards())
	if err != nil {
		return err
	}
	w.setActive(capacity.OwnerState == forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE)
	if !w.active {
		if denied, err = w.stopReservations(ctx); err != nil {
			return err
		}
		capacity, err = w.admission.LookupWorkerCapacityAdmission(ctx, w.workerKey)
		if err != nil {
			return err
		}
		w.setActive(capacity.OwnerState == forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE)
		if !w.active {
			return pendingStopError(denied)
		}
	}
	return deniedStopError(denied)
}

// stopReservations stops the Worker's persisted runtimes. It returns the stops
// this Worker is denied, or an ErrWorkerStopPending when any other runtime
// remains. The caller holds mtx, which it releases meanwhile.
func (w *WorkerAdmission) stopReservations(ctx context.Context) (denied, err error) {
	// Let claim renewal run while the runtimes stop.
	ref, epoch := w.ref, w.epoch
	w.mtx.Unlock()
	defer w.mtx.Lock()
	denied, err = w.admission.StopWorkerReservations(ctx, w.workerKey, ref, epoch)
	if err != nil {
		return denied, pendingStopError(stderrors.Join(denied, err))
	}
	return denied, nil
}

// stopAndRelease stops the runtime of one reservation and credits its capacity
// once. A stop can last as long as the runtime's stop timeout, so mtx covers
// only the read of the claim. Claim renewal and other work go on meanwhile, and
// the claim epoch and the reservation generation fence the credit. A stop that
// fails or does not confirm leaves the capacity debited, and Renew tries it
// again unless this Worker must not stop the runtime.
func (w *WorkerAdmission) stopAndRelease(ctx context.Context, key string, generation uint64) (*forge_runtime.CleanupReceipt, error) {
	// Stop under the claim held now.
	w.mtx.Lock()
	ref, epoch := w.ref, w.epoch
	w.mtx.Unlock()
	receipt, err := w.admission.StopAndRelease(ctx, ref, epoch, key, generation)

	// Remember the reservation while this generation still holds its capacity.
	settled := err == nil && receipt.GetRuntimeStopped() || errors.Is(err, forge_runtime.ErrStopDenied)
	if !settled {
		res, lookupErr := w.admission.LookupReservation(ctx, key)
		settled = errors.Is(lookupErr, forge_runtime.ErrReservationNotFound) ||
			lookupErr == nil && (res.State.Terminal() || res.Generation != generation)
	}
	w.mtx.Lock()
	if !settled {
		if w.unstopped[key] < generation {
			w.unstopped[key] = generation
		}
	} else if w.unstopped[key] == generation {
		delete(w.unstopped, key)
	}
	w.mtx.Unlock()
	return receipt, err
}

// retryStops tries the stops again that did not confirm when their Execution
// released them. It returns ErrWorkerStopPending while one remains. The caller
// holds mtx, which it releases meanwhile.
func (w *WorkerAdmission) retryStops(ctx context.Context) error {
	// Take the reservations to stop.
	if len(w.unstopped) == 0 {
		return nil
	}
	pending := maps.Clone(w.unstopped)
	w.mtx.Unlock()
	defer w.mtx.Lock()

	// Try each stop once.
	var failed []error
	for key, generation := range pending {
		receipt, err := w.stopAndRelease(ctx, key, generation)
		if err == nil && !receipt.GetRuntimeStopped() {
			err = errors.New("runtime stop did not confirm")
		}
		if err != nil {
			failed = append(failed, errors.Wrapf(err, "reservation %s", key))
		}
	}
	if len(failed) != 0 {
		return pendingStopError(stderrors.Join(failed...))
	}
	return nil
}

// pendingStopError returns ErrWorkerStopPending with cause as its reason, if
// there is one.
func pendingStopError(cause error) error {
	if cause == nil {
		return ErrWorkerStopPending
	}
	return errors.Wrap(ErrWorkerStopPending, cause.Error())
}

// deniedStopError returns ErrWorkerStopDenied with denied as its reason, or
// nil without one.
func deniedStopError(denied error) error {
	if denied == nil {
		return nil
	}
	return errors.Wrap(ErrWorkerStopDenied, denied.Error())
}

// Renew extends the live Worker claim while this execution owns capacity, and
// finishes a pending drain or stop. It returns ErrWorkerStopDenied as ApplyDeclaration
// does.
func (w *WorkerAdmission) Renew(ctx context.Context) error {
	// Hold the Worker claim state and skip renewal after drain completes.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if w.epoch == 0 {
		return nil
	}

	// Extend the Worker claim and reservation leases.
	capacity, err := w.admission.RenewWorkerClaim(ctx, w.workerKey, w.ref)
	if err != nil {
		return err
	}
	w.epoch = capacity.OwnerEpoch
	if err := w.admission.RenewWorkerReservations(ctx, w.workerKey, w.ref); err != nil {
		return err
	}

	// Credit the capacity of runtimes that did not stop when their Execution
	// ended. A draining Worker stops them with all others below.
	if capacity.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_DRAINING {
		return w.retryStops(ctx)
	}

	// Reconcile draining capacity only when Docker launch permits cleanup.
	if !w.launchMtx.TryLock() {
		return nil
	}
	defer w.launchMtx.Unlock()

	// Bound pending runtime stop reconciliation by the owner lease.
	stopCtx, cancel := context.WithTimeout(ctx, forge_runtime.DefaultOwnerLeaseDuration/3)
	defer cancel()

	// Complete drain when the declaration is absent or retargeted.
	if w.declaration == nil || w.declaration.GetWorkerObjectKey() != w.workerKey {
		ref, epoch := w.ref, w.epoch
		w.mtx.Unlock()
		err := w.drain(stopCtx, ref, epoch)
		w.mtx.Lock()
		if err != nil {
			return errors.Wrap(ErrWorkerStopPending, err.Error())
		}
		w.epoch = 0
		return nil
	}

	// Stop remaining reservations before restoring the declared Worker capacity.
	denied, err := w.stopReservations(stopCtx)
	if err != nil {
		return err
	}

	// Observe the retained declaration and reopen active admission.
	observed := w.observedBackends(ctx, w.declaration.GetBackends())
	capacity, err = w.admission.ObserveWorker(ctx, w.workerKey, w.ref, w.epoch,
		w.declaration.GetMilliCpu(), w.declaration.GetMemoryBytes(), observed, w.declaration.GetCards())
	if err != nil {
		return err
	}
	w.setActive(capacity.OwnerState == forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE)
	if !w.active {
		return pendingStopError(denied)
	}
	return deniedStopError(denied)
}

// StartRenewing renews the Worker claim and active reservation leases until
// the returned stop function runs. Renewal runs on a detached context so
// caller cancellation still lets leases renew while runtimes drain and stop.
// Non-nil renewal errors while active are delivered to onErr when non-nil.
func (w *WorkerAdmission) StartRenewing(ctx context.Context, onErr func(error)) func() {
	// Snapshot renewal timing configuration under the Worker state lock.
	if ctx == nil {
		ctx = context.Background()
	}
	w.mtx.Lock()
	interval := w.renewInterval
	tick := w.renewTick
	afterRenew := w.afterRenew
	w.mtx.Unlock()
	if interval <= 0 {
		interval = forge_runtime.DefaultOwnerLeaseDuration / 3
	}

	// Run the lease renewal loop on a detached context until stop runs.
	renewCtx, cancelRenew := context.WithCancel(context.WithoutCancel(ctx))
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		w.runRenewLoop(renewCtx, tick, interval, afterRenew, onErr)
	}()

	// Return an idempotent stop callback that cancels renewal and waits for exit.
	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancelRenew()
			<-renewDone
		})
	}
}

// runRenewLoop ticks on tick (or a deadline ticker of interval) and calls Renew
// until renewCtx is canceled.
func (w *WorkerAdmission) runRenewLoop(
	renewCtx context.Context,
	tick <-chan time.Time,
	interval time.Duration,
	afterRenew func(error),
	onErr func(error),
) {
	// Start a deadline ticker when no deterministic test clock was injected.
	if tick == nil {
		//gostyle:timer deadline
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		tick = ticker.C
	}

	// Renew the Worker claim and active reservations on each deadline tick.
	for {
		select {
		case <-renewCtx.Done():
			return
		case <-tick:
			callCtx, cancelCall := context.WithTimeout(renewCtx, forge_runtime.DefaultOwnerLeaseDuration/4)
			err := w.Renew(callCtx)
			cancelCall()
			if afterRenew != nil {
				afterRenew(err)
			}
			if err != nil && renewCtx.Err() == nil && onErr != nil {
				onErr(err)
			}
		}
	}
}

// Close drains this Worker's remaining runtimes on a clean execution exit.
// A crashed process leaves the claim to expire at its lease deadline.
func (w *WorkerAdmission) Close(ctx context.Context) error {
	// Fence new Worker reservations on execution exit.
	w.mtx.Lock()
	w.setActive(false)
	w.mtx.Unlock()

	// Wait for Docker launches before inspecting the remaining Worker claim. A
	// renewal that held launchMtx may have reopened admission.
	w.launchMtx.Lock()
	defer w.launchMtx.Unlock()
	w.mtx.Lock()
	defer w.mtx.Unlock()
	w.setActive(false)
	if w.ref.DeviceObjectKey == "" {
		return nil
	}

	// Skip cleanup when the durable Worker capacity record is already absent.
	if _, err := w.admission.LookupWorkerCapacityAdmission(ctx, w.workerKey); errors.Is(err, forge_runtime.ErrWorkerNotObserved) {
		return nil
	} else if err != nil {
		return err
	}

	// Drain Worker runtimes without blocking claim renewal.
	ref, epoch := w.ref, w.epoch
	w.mtx.Unlock()
	err := w.drain(ctx, ref, epoch)
	w.mtx.Lock()
	if err != nil {
		return err
	}
	w.epoch = 0
	return nil
}

// drain stops the Worker's runtimes before removing its claim, allowing
// renewal until stop custody has been confirmed.
func (w *WorkerAdmission) drain(ctx context.Context, ref forge_runtime.WorkerClaimRef, epoch uint64) error {
	if _, err := w.admission.BeginDrainCapacity(ctx, w.workerKey, ref, epoch); err != nil {
		return err
	}
	if denied, err := w.admission.StopWorkerReservations(ctx, w.workerKey, ref, epoch); denied != nil || err != nil {
		return stderrors.Join(denied, err)
	}
	return w.admission.CompleteDrainCapacity(ctx, w.workerKey, ref, epoch)
}

// setActive changes whether new Docker reservations are admitted and wakes the
// reservations waiting for admission. The caller holds mtx.
func (w *WorkerAdmission) setActive(active bool) {
	if w.active == active {
		return
	}
	w.active = active
	close(w.changed)
	w.changed = make(chan struct{})
}

// Reserve debits the Docker target's explicit request under the current claim.
// While the Worker is draining or undeclared, or the request fits the Worker
// but live reservations hold the capacity the request needs, Reserve holds
// the reservation until those conditions change, so the Execution waits
// instead of failing. Reserve returns only when the debit is made, the context
// ends, or the request fails, such as one
// the Worker could never hold. waiting hears of the capacity wait once, when
// the first try finds the Worker busy, and of its end before a grant returns.
func (w *WorkerAdmission) Reserve(
	ctx context.Context,
	executionKey string,
	conf *forge_lib_docker.Config,
	waiting forge_lib_docker.Waiting,
) (forge_lib_docker.Reservation, error) {
	// Read Execution placement from a scoped World transaction.
	tx, err := w.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	execution, executionState, err := forge_execution.LookupExecution(ctx, tx, executionKey)
	world.ReleaseObjectState(executionState)
	tx.Discard()
	if err != nil {
		return nil, err
	}

	// Require the Execution placement to match this Worker and peer.
	if placement := execution.GetPlacement(); placement.SizeVT() != 0 &&
		(placement.GetWorkerObjectKey() != w.workerKey || placement.GetPeerId() != w.peerID.String()) {
		return nil, errors.Errorf("execution %s is placed on Worker %s peer %s", executionKey, placement.GetWorkerObjectKey(), placement.GetPeerId())
	}

	// Retry while busy, reporting the wait once. Every debit and credit writes
	// the capacity record, so its next revision after the read that preceded a
	// busy try wakes the wait.
	request := &forge_runtime.ResourceRequest{
		MilliCpu:    conf.GetMilliCpu(),
		MemoryBytes: conf.GetMemoryBytes(),
		Backend:     "docker",
		Cards:       conf.GetCards(),
	}
	ws := world.NewEngineWorldState(w.engine, false)
	capacityKey := forge_runtime.BuildWorkerCapacityObjectKey(w.workerKey)
	var waited bool
	for {
		seen, err := world.GetObjectRoot(ctx, ws, capacityKey)
		if err != nil {
			return nil, err
		}
		grant, err := w.reserve(ctx, executionKey, request, conf)
		if !errors.Is(err, forge_runtime.ErrCapacityExhausted) {
			if err != nil || !waited {
				return grant, err
			}
			if err := clearWaiting(ctx, waiting, grant); err != nil {
				return nil, err
			}
			return grant, nil
		}
		if !waited {
			if err := waiting(ctx, forge_target.NewCapacityWaiting(w.workerKey, request)); err != nil {
				return nil, errors.Wrap(err, "report capacity wait")
			}
			waited = true
		}
		if err := world.WaitObjectChange(ctx, ws, seen); err != nil {
			return nil, err
		}
	}
}

// clearWaiting clears a reported capacity wait once Reserve holds its grant,
// releasing the grant when the Execution no longer takes the write.
func clearWaiting(ctx context.Context, waiting forge_lib_docker.Waiting, grant *workerDockerReservation) error {
	err := waiting(ctx, nil)
	if err == nil {
		return nil
	}
	if relErr := grant.Release(context.WithoutCancel(ctx)); relErr != nil {
		return errors.Wrapf(err, "clear capacity wait; release: %v", relErr)
	}
	return errors.Wrap(err, "clear capacity wait")
}

// reserve waits for the Worker to admit work, stops what an earlier run left,
// and tries one debit under the active claim.
func (w *WorkerAdmission) reserve(
	ctx context.Context,
	executionKey string,
	request *forge_runtime.ResourceRequest,
	conf *forge_lib_docker.Config,
) (*workerDockerReservation, error) {
	// Wait until this Worker can run the Execution.
	if err := w.lockActive(ctx, executionKey); err != nil {
		return nil, err
	}
	defer w.mtx.Unlock()

	// Reserve under the active Worker claim and name the runtime.
	res, err := w.admission.ReserveForClaim(ctx, w.workerKey, executionKey, request, w.ref, w.epoch)
	if err != nil {
		return nil, err
	}
	devices, err := cardDevices(w.declaration.GetCards(), res.GetCardIds())
	if err != nil {
		_, _ = w.admission.StopAndRelease(context.WithoutCancel(ctx), w.ref, w.epoch, res.ObjectKey(), res.Generation)
		return nil, err
	}
	name := forge_lib_docker.ContainerName(res.ObjectKey(), res.Generation)
	return &workerDockerReservation{
		worker:     w,
		key:        res.ObjectKey(),
		generation: res.Generation,
		name:       name,
		conf:       conf.CloneVT(),
		devices:    devices,
	}, nil
}

// lockActive waits until the Worker admits work and no earlier run of the
// Execution holds a reservation, then returns with mtx held. The Execution
// controller starts a run only after the one before it drained, so a
// reservation that is left belongs to a runtime whose stop did not confirm.
// lockActive stops it first, since a runtime launches once per reservation. It
// fails without mtx when that stop fails again.
func (w *WorkerAdmission) lockActive(ctx context.Context, executionKey string) error {
	for {
		// Wait for the Worker to admit work.
		w.mtx.Lock()
		if !w.active {
			changed := w.changed
			w.mtx.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-changed:
			}
			continue
		}

		// Take the Worker when the Execution holds nothing on it.
		key := forge_runtime.BuildReservationObjectKey(executionKey)
		left, err := w.admission.LookupReservation(ctx, key)
		if errors.Is(err, forge_runtime.ErrReservationNotFound) ||
			err == nil && (left.State.Terminal() || left.WorkerObjectKey != w.workerKey) {
			return nil
		}
		w.mtx.Unlock()
		if err != nil {
			return err
		}

		// Stop what the earlier run left, then look again.
		receipt, err := w.stopAndRelease(ctx, key, left.Generation)
		if err == nil && !receipt.GetRuntimeStopped() {
			err = errors.New("runtime stop did not confirm")
		}
		if err != nil {
			return errors.Wrap(err, "stop the runtime of an earlier run")
		}
	}
}

// cardDevices returns the host device nodes of the reserved cards, each once,
// from the cards this Worker detected on its host.
func cardDevices(cards []*s4wave_device.GraphicsCard, ids []string) ([]string, error) {
	// Index the detected cards by id.
	byID := make(map[string]*s4wave_device.GraphicsCard, len(cards))
	for _, card := range cards {
		byID[card.GetId()] = card
	}

	// Collect each reserved card's nodes. Cards share /dev/kfd.
	var devices []string
	seen := make(map[string]struct{})
	for _, id := range ids {
		card, ok := byID[id]
		if !ok {
			return nil, errors.Errorf("reserved card %s is not on this host", id)
		}
		for _, device := range card.GetDevicePaths() {
			if _, dup := seen[device]; !dup {
				seen[device] = struct{}{}
				devices = append(devices, device)
			}
		}
	}
	return devices, nil
}

// workerDockerReservation couples a durable reservation to one named runtime.
type workerDockerReservation struct {
	worker     *WorkerAdmission
	key        string
	generation uint64
	name       string
	conf       *forge_lib_docker.Config
	devices    []string
}

// Devices returns the reserved cards' host device nodes.
func (r *workerDockerReservation) Devices() []string {
	return r.devices
}

// Launch records stop custody and holds the launch fence through create and start.
func (r *workerDockerReservation) Launch(ctx context.Context, createAndStart func(string) error) error {
	// Hold the Docker launch fence and require active Worker capacity.
	w := r.worker
	w.launchMtx.Lock()
	defer w.launchMtx.Unlock()
	w.mtx.Lock()
	if !w.active {
		w.mtx.Unlock()
		return forge_runtime.ErrCapacityDraining
	}

	// Resolve the Docker stop command and persist runtime custody.
	command := r.conf.GetDockerPath()
	if command == "" {
		command = "docker"
	}
	identity := &forge_runtime.BackendRuntimeIdentity{
		Backend: "docker", Id: r.name, StopCommand: command,
		StopEnv: forge_lib_docker.BuildDaemonEnv(r.conf), StopTimeoutSeconds: r.conf.GetStopTimeoutSeconds(),
	}
	if _, err := w.admission.ActivateForClaim(ctx, r.key, identity, w.ref, w.epoch); err != nil {
		w.mtx.Unlock()
		return err
	}

	// Release the Worker state lock before creating the named runtime.
	w.mtx.Unlock()
	return createAndStart(r.name)
}

// Release stops the named runtime and credits its reservation once.
func (r *workerDockerReservation) Release(ctx context.Context) error {
	_, err := r.worker.stopAndRelease(ctx, r.key, r.generation)
	return err
}

// CheckConsent enforces local DevicePolicy / daemon-owned Worker declaration
// consent for sandbox backends. It fails closed whenever the Worker is inactive
// or backendID is absent from the active declaration's approved backends.
func (w *WorkerAdmission) CheckConsent(_ context.Context, _ string, backendID string, _ *forge_sandbox.SandboxSpec) error {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if !w.active || w.declaration == nil || !slices.Contains(w.declaration.GetBackends(), backendID) {
		return errors.Wrapf(forge_sandbox.ErrPolicyDenied, "backend %q is not approved by local Worker declaration", backendID)
	}
	return nil
}

// hasRemovedBackend reports whether any backend previously offered is absent
// from next.
func hasRemovedBackend(prev, next []string) bool {
	present := make(map[string]struct{}, len(next))
	for _, b := range next {
		present[b] = struct{}{}
	}
	for _, b := range prev {
		if _, ok := present[b]; !ok {
			return true
		}
	}
	return false
}

// SandboxAdmission returns the forge_lib_sandbox.Admission view backed by w's
// single forge/runtime capacity ledger.
func (w *WorkerAdmission) SandboxAdmission() forge_lib_sandbox.Admission {
	return &workerSandboxAdmission{worker: w}
}

// workerSandboxAdmission adapts WorkerAdmission to forge_lib_sandbox.Admission
// so bwrap, s4fs-ns, and future sandbox backends share the exact same
// forge/runtime WorkerCapacity and Reservation ledger as Docker.
type workerSandboxAdmission struct {
	// worker is the owning WorkerAdmission instance.
	worker *WorkerAdmission
}

// Reserve debits the sandbox spec's CPU, memory, and GPU card request under
// the Worker's active capacity claim, waiting while capacity is temporarily
// exhausted and failing closed on permanent refusals.
func (a *workerSandboxAdmission) Reserve(
	ctx context.Context,
	executionKey string,
	backendID string,
	spec *forge_sandbox.SandboxSpec,
	waiting forge_lib_sandbox.Waiting,
) (forge_lib_sandbox.Reservation, error) {
	// Read Execution placement from a scoped World transaction when present.
	w := a.worker
	tx, err := w.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	execution, executionState, err := forge_execution.LookupExecution(ctx, tx, executionKey)
	world.ReleaseObjectState(executionState)
	tx.Discard()
	if err != nil && !errors.Is(err, world.ErrObjectNotFound) {
		return nil, err
	}
	if placement := execution.GetPlacement(); placement.SizeVT() != 0 &&
		(placement.GetWorkerObjectKey() != w.workerKey || placement.GetPeerId() != w.peerID.String()) {
		return nil, errors.Errorf("execution %s is placed on Worker %s peer %s", executionKey, placement.GetWorkerObjectKey(), placement.GetPeerId())
	}

	// Retry while capacity is exhausted, reporting the wait once.
	request := spec.ResourceRequest(backendID)
	ws := world.NewEngineWorldState(w.engine, false)
	capacityKey := forge_runtime.BuildWorkerCapacityObjectKey(w.workerKey)
	var waited bool
	for {
		seen, err := world.GetObjectRoot(ctx, ws, capacityKey)
		if err != nil {
			return nil, err
		}
		grant, err := a.reserveOnce(ctx, executionKey, request)
		if !errors.Is(err, forge_runtime.ErrCapacityExhausted) {
			if err != nil || !waited {
				return grant, err
			}
			if waiting != nil {
				if clearErr := waiting(ctx, nil); clearErr != nil {
					_, _ = grant.Release(context.WithoutCancel(ctx))
					return nil, errors.Wrap(clearErr, "clear sandbox capacity wait")
				}
			}
			return grant, nil
		}
		if !waited && waiting != nil {
			if waitErr := waiting(ctx, forge_target.NewCapacityWaiting(w.workerKey, request)); waitErr != nil {
				return nil, errors.Wrap(waitErr, "report sandbox capacity wait")
			}
			waited = true
		}
		if err := world.WaitObjectChange(ctx, ws, seen); err != nil {
			return nil, err
		}
	}
}

// reserveOnce waits for the Worker claim to become active, stops what an earlier
// run left, and debits one generation-fenced Reservation.
func (a *workerSandboxAdmission) reserveOnce(
	ctx context.Context,
	executionKey string,
	request *forge_runtime.ResourceRequest,
) (*workerSandboxReservation, error) {
	// Wait until this Worker can run the Execution.
	w := a.worker
	if err := w.lockActive(ctx, executionKey); err != nil {
		return nil, err
	}
	defer w.mtx.Unlock()

	// Reserve under the active Worker claim and derive the deterministic
	// runtime identifier.
	res, err := w.admission.ReserveForClaim(ctx, w.workerKey, executionKey, request, w.ref, w.epoch)
	if err != nil {
		return nil, err
	}
	devices, err := cardDevices(w.declaration.GetCards(), res.GetCardIds())
	if err != nil {
		_, _ = w.admission.StopAndRelease(context.WithoutCancel(ctx), w.ref, w.epoch, res.ObjectKey(), res.Generation)
		return nil, err
	}
	runtimeID := "spacewave-sbx-" + path.Base(res.ObjectKey()) + "-" + strconv.FormatUint(res.Generation, 10)
	return &workerSandboxReservation{
		worker:     w,
		key:        res.ObjectKey(),
		generation: res.Generation,
		runtimeID:  runtimeID,
		backendID:  request.GetBackend(),
		devices:    devices,
	}, nil
}

// workerSandboxReservation couples a durable forge/runtime Reservation to one
// SandboxRuntime instance.
type workerSandboxReservation struct {
	// worker is the owning WorkerAdmission.
	worker *WorkerAdmission
	// key is the durable Reservation object key.
	key string
	// generation is the fenced Reservation generation.
	generation uint64
	// runtimeID is the deterministic runtime identifier for this generation.
	runtimeID string
	// backendID is the selected sandbox backend identifier.
	backendID string
	// devices lists host device paths for reserved graphics cards.
	devices []string
}

// ReservationObjectKey returns the durable Forge Reservation object key.
func (r *workerSandboxReservation) ReservationObjectKey() string {
	return r.key
}

// Generation returns the fenced Reservation generation.
func (r *workerSandboxReservation) Generation() uint64 {
	return r.generation
}

// Devices returns the host device nodes of the reserved graphics cards.
func (r *workerSandboxReservation) Devices() []string {
	return r.devices
}

// Launch records BackendRuntimeIdentity custody under the Worker's launch fence
// and runs start to boot the sandbox backend.
func (r *workerSandboxReservation) Launch(
	ctx context.Context,
	start func(runtimeID string) (*forge_runtime.BackendRuntimeIdentity, error),
) error {
	// Hold the Worker launch fence and require active capacity.
	w := r.worker
	w.launchMtx.Lock()
	defer w.launchMtx.Unlock()
	w.mtx.Lock()
	if !w.active {
		w.mtx.Unlock()
		return forge_runtime.ErrCapacityDraining
	}

	// Persist runtime custody in the Reservation before starting the backend.
	identity := &forge_runtime.BackendRuntimeIdentity{
		Backend: r.backendID,
		Id:      r.runtimeID,
	}
	if _, err := w.admission.ActivateForClaim(ctx, r.key, identity, w.ref, w.epoch); err != nil {
		w.mtx.Unlock()
		return err
	}
	w.mtx.Unlock()

	// Start the sandbox backend outside the Worker state lock.
	_, err := start(r.runtimeID)
	return err
}

// Release stops the runtime through Forge's RuntimeStopper, confirming
// CleanupReceipt.RuntimeStopped before crediting capacity back once.
func (r *workerSandboxReservation) Release(ctx context.Context) (*forge_runtime.CleanupReceipt, error) {
	return r.worker.stopAndRelease(ctx, r.key, r.generation)
}

// _ is a type assertion.
var (
	_ forge_lib_docker.Admission  = (*WorkerAdmission)(nil)
	_ forge_sandbox.PolicyConsent = (*WorkerAdmission)(nil)
	_ forge_lib_sandbox.Admission = (*workerSandboxAdmission)(nil)
)
