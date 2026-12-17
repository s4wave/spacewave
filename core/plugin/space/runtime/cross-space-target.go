package plugin_space_runtime

import (
	"context"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/sobject"
	space "github.com/s4wave/spacewave/core/space"
	"github.com/sirupsen/logrus"
)

// crossSpaceTargetObserver observes one target Space's mount and SharedObject
// role state until ctx ends, calling update on every state transition.
type crossSpaceTargetObserver func(
	ctx context.Context,
	target *device_policy.SpaceAddress,
	update func(crossSpaceTargetState),
)

// crossSpaceTargetWatcher holds one refcounted watcher goroutine for one target
// Space within a Space generation.
type crossSpaceTargetWatcher struct {
	// target is the immutable target SpaceAddress observed by this watcher.
	target *device_policy.SpaceAddress
	// refs counts active policy/WatchReach holders interested in this target.
	refs int
	// cancel stops the watcher goroutine when refs reaches zero.
	cancel context.CancelFunc
	// done closes when the watcher goroutine exits.
	done chan struct{}
}

// crossSpaceTargetRegistry owns at most one live mount/role observer per
// (generation, target SpaceAddress), sharing it across all WatchReach streams
// and active leases for that target.
type crossSpaceTargetRegistry struct {
	// ctx is the generation lifecycle context.
	ctx context.Context
	// table receives target mount and role transitions.
	table *crossSpaceLeaseTable
	// observe runs the observation loop for one target Space.
	observe crossSpaceTargetObserver

	// mtx guards closed, watchers, and exiting.
	mtx sync.Mutex
	// closed prevents retain from starting new watchers after close.
	closed bool
	// watchers maps targetKey -> active refcounted watcher.
	watchers map[string]*crossSpaceTargetWatcher
	// exiting maps targetKey -> most recent stopping watcher so a replacement
	// watcher waits for exit before observing and close clears its cached state.
	exiting map[string]*crossSpaceTargetWatcher
}

// newCrossSpaceTargetRegistry constructs a refcounted target watcher registry.
func newCrossSpaceTargetRegistry(
	ctx context.Context,
	table *crossSpaceLeaseTable,
	observe crossSpaceTargetObserver,
) *crossSpaceTargetRegistry {
	return &crossSpaceTargetRegistry{
		ctx:      ctx,
		table:    table,
		observe:  observe,
		watchers: make(map[string]*crossSpaceTargetWatcher),
		exiting:  make(map[string]*crossSpaceTargetWatcher),
	}
}

// retain increments the reference count for target, starting an observer if
// none is running, and returns an idempotent release function.
func (r *crossSpaceTargetRegistry) retain(target *device_policy.SpaceAddress) func() {
	// Increment refcount or launch one watcher under lock.
	key := spaceAddressKey(target)
	targetCopy := target.CloneVT()
	r.mtx.Lock()
	if r.closed {
		r.mtx.Unlock()
		return func() {}
	}
	watcher, ok := r.watchers[key]
	if !ok {
		var prevDone chan struct{}
		if prev := r.exiting[key]; prev != nil {
			prevDone = prev.done
		}
		watchCtx, cancel := context.WithCancel(r.ctx)
		watcher = &crossSpaceTargetWatcher{
			target: targetCopy,
			refs:   1,
			cancel: cancel,
			done:   make(chan struct{}),
		}
		r.watchers[key] = watcher
		go func() {
			// Gate observer emissions so late callbacks cannot write after done closes.
			var emitMtx sync.Mutex
			retired := false
			defer func() {
				// Retire this watcher's update closure before signaling completion.
				emitMtx.Lock()
				retired = true
				emitMtx.Unlock()
				close(watcher.done)
			}()
			if prevDone != nil {
				<-prevDone
			}
			if watchCtx.Err() != nil {
				return
			}
			r.observe(watchCtx, targetCopy, func(state crossSpaceTargetState) {
				emitMtx.Lock()
				if !retired {
					r.table.setTargetState(targetCopy, state)
				}
				emitMtx.Unlock()
			})
		}()
	} else {
		watcher.refs++
	}
	r.mtx.Unlock()

	// Return an idempotent release function that stops the watcher at zero refs.
	var once sync.Once
	return func() {
		once.Do(func() {
			// Decrement refcount under lock and mark the watcher exiting at zero refs.
			r.mtx.Lock()
			cur, exists := r.watchers[key]
			if !exists || cur != watcher {
				r.mtx.Unlock()
				return
			}
			cur.refs--
			if cur.refs > 0 {
				r.mtx.Unlock()
				return
			}
			delete(r.watchers, key)
			r.exiting[key] = cur
			r.mtx.Unlock()

			// Stop the observer goroutine and wait for exit before clearing cached state.
			cur.cancel()
			<-cur.done

			// Clear cached target state atomically under r.mtx when this watcher is
			// still the latest exiting watcher and no replacement was started.
			r.mtx.Lock()
			stillLatest := r.exiting[key] == cur
			if stillLatest {
				delete(r.exiting, key)
			}
			if stillLatest {
				if _, replaced := r.watchers[key]; !replaced {
					r.table.clearTargetState(targetCopy)
				}
			}
			r.mtx.Unlock()
		})
	}
}

// close marks the registry closed, cancels every running target observer,
// waits for all active and exiting watchers, and clears their cached table state.
func (r *crossSpaceTargetRegistry) close() {
	// Mark closed and detach all active and exiting watchers under lock.
	r.mtx.Lock()
	r.closed = true
	active := make([]*crossSpaceTargetWatcher, 0, len(r.watchers))
	for key, w := range r.watchers {
		active = append(active, w)
		delete(r.watchers, key)
	}
	exiting := make([]*crossSpaceTargetWatcher, 0, len(r.exiting))
	for key, w := range r.exiting {
		exiting = append(exiting, w)
		delete(r.exiting, key)
	}
	r.mtx.Unlock()

	// Cancel and wait for every watcher goroutine to exit cleanly.
	for _, w := range active {
		w.cancel()
	}
	for _, w := range active {
		<-w.done
		r.table.clearTargetState(w.target)
	}
	for _, w := range exiting {
		<-w.done
		r.table.clearTargetState(w.target)
	}
}

// newBusTargetObserver builds the production target Space observer on parent
// bus b. It mounts the target Space SharedObject when present and watches its
// live SharedObject state and health with zero polling timers.
func newBusTargetObserver(le *logrus.Entry, parent bus.Bus) crossSpaceTargetObserver {
	return func(ctx context.Context, target *device_policy.SpaceAddress, update func(crossSpaceTargetState)) {
		// Start unmounted until the SharedObject resolves on parent.
		update(crossSpaceTargetState{
			mounted: false,
			reason:  "waiting for target Space " + target.GetSpaceId() + " to mount",
		})
		ref := sobject.NewSharedObjectRef(
			target.GetProviderId(),
			target.GetAccountId(),
			target.GetSpaceId(),
			target.GetSpaceId(),
		)
		if err := ref.Validate(); err != nil {
			update(crossSpaceTargetState{mounted: false, reason: err.Error()})
			return
		}

		// Hold generation-fenced role watcher state for the target SharedObject.
		dir := sobject.NewMountSharedObject(ref)
		var stateMtx sync.Mutex
		var closed bool
		var current sobject.SharedObject
		var watchGen uint64
		var watchCancel context.CancelFunc
		var watchDone chan struct{}

		// Define generation-checked state emission and watcher detachment helpers.
		emitForGen := func(gen uint64, st crossSpaceTargetState) {
			stateMtx.Lock()
			ok := !closed && watchGen == gen
			stateMtx.Unlock()
			if ok {
				update(st)
			}
		}
		detachWatchLocked := func() (context.CancelFunc, chan struct{}) {
			cancel, done := watchCancel, watchDone
			watchCancel = nil
			watchDone = nil
			return cancel, done
		}

		// Add the MountSharedObject directive and clean up on exit.
		di, dref, err := parent.AddDirective(ctx, dir, nil)
		if err != nil {
			update(crossSpaceTargetState{mounted: false, reason: err.Error()})
			return
		}
		defer dref.Release()
		defer func() {
			// Mark closed, detach the active role watcher under lock, and wait for exit unlocked.
			stateMtx.Lock()
			closed = true
			watchGen++
			cancel, done := detachWatchLocked()
			stateMtx.Unlock()
			if cancel != nil {
				cancel()
				<-done
			}
		}()

		// Track the mounted SharedObject value and restart its role watcher on changes.
		releaseStateCb := di.AddStateCallback(func(_ bool, _ []error, vals []directive.AttachedValue) {
			// Pick the current mounted SharedObject value, if any.
			var nextSO sobject.SharedObject
			for _, val := range vals {
				if so, ok := val.GetValue().(sobject.SharedObject); ok && so != nil {
					nextSO = so
					break
				}
			}

			// Swap the active role watcher under lock and join the prior watcher unlocked.
			stateMtx.Lock()
			if closed || current == nextSO {
				stateMtx.Unlock()
				return
			}
			watchGen++
			gen := watchGen
			prevCancel, prevDone := detachWatchLocked()
			current = nextSO
			if nextSO == nil {
				stateMtx.Unlock()
				if prevCancel != nil {
					prevCancel()
					<-prevDone
				}
				emitForGen(gen, crossSpaceTargetState{
					mounted: false,
					reason:  "target Space " + target.GetSpaceId() + " unmounted",
				})
				return
			}

			// Start the role/health watcher for the newly mounted SharedObject.
			wCtx, wCancel := context.WithCancel(ctx)
			wDone := make(chan struct{})
			watchCancel = wCancel
			watchDone = wDone
			stateMtx.Unlock()
			if prevCancel != nil {
				prevCancel()
				<-prevDone
			}
			go func() {
				defer wCancel()
				defer close(wDone)
				watchSharedObjectRole(wCtx, le, nextSO, func(st crossSpaceTargetState) {
					emitForGen(gen, st)
				})
			}()
		})
		defer releaseStateCb()

		// Hold the reactive directive subscription until ctx ends.
		<-ctx.Done()
	}
}

// watchSharedObjectRole watches so's live SharedObject state and health
// containers and emits mount/role updates without polling.
func watchSharedObjectRole(
	ctx context.Context,
	le *logrus.Entry,
	so sobject.SharedObject,
	update func(crossSpaceTargetState),
) {
	// Acquire the SharedObject state container and optional health container.
	stateCtr, relState, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		if ctx.Err() == nil {
			le.WithError(err).Debug("cross-space target SharedObject state unavailable")
			update(crossSpaceTargetState{mounted: false, reason: err.Error()})
		}
		return
	}
	defer relState()

	// Optionally subscribe to the SharedObject's live health container.
	var healthCtr ccontainer.Watchable[*sobject.SharedObjectHealth]
	if accessor, ok := so.(sobject.SharedObjectHealthAccessor); ok {
		hc, relHealth, herr := accessor.AccessSharedObjectHealth(ctx, nil)
		if herr == nil {
			defer relHealth()
			healthCtr = hc
		}
	}

	// Recompute role readiness whenever state or health changes using a shared
	// broadcast wake channel.
	var bcast broadcast.Broadcast
	wake := func() {
		bcast.HoldLock(func(signal func(), _ func() <-chan struct{}) {
			signal()
		})
	}
	wakeCtx, wakeCancel := context.WithCancel(ctx)
	defer wakeCancel()

	// Forward state and health container updates onto the shared broadcast.
	go func() {
		var last sobject.SharedObjectStateSnapshot
		for {
			next, werr := stateCtr.WaitValueChange(wakeCtx, last, nil)
			if werr != nil {
				return
			}
			last = next
			wake()
		}
	}()
	if healthCtr != nil {
		go func() {
			var last *sobject.SharedObjectHealth
			for {
				next, werr := healthCtr.WaitValueChange(wakeCtx, last, nil)
				if werr != nil {
					return
				}
				last = next
				wake()
			}
		}()
	}

	// Evaluate the initial snapshot and re-evaluate on every state/health wakeup.
	for {
		var waitCh <-chan struct{}
		bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			waitCh = getWaitCh()
		})

		snap := stateCtr.GetValue()
		var health *sobject.SharedObjectHealth
		if healthCtr != nil {
			health = healthCtr.GetValue()
		}
		update(evaluateTargetSharedObjectState(ctx, so, snap, health))

		select {
		case <-ctx.Done():
			return
		case <-waitCh:
		}
	}
}

// evaluateTargetSharedObjectState derives mounted and roleOK from a live
// SharedObject snapshot and optional health value.
func evaluateTargetSharedObjectState(
	ctx context.Context,
	so sobject.SharedObject,
	snap sobject.SharedObjectStateSnapshot,
	health *sobject.SharedObjectHealth,
) crossSpaceTargetState {
	// A nil snapshot means the SharedObject is still loading.
	if snap == nil {
		return crossSpaceTargetState{
			mounted: false,
			reason:  "target Space SharedObject is still loading",
		}
	}
	cfg, err := snap.GetConfig(ctx)
	if err != nil || cfg == nil {
		return crossSpaceTargetState{
			mounted: false,
			reason:  "target Space configuration is unavailable",
		}
	}

	// Require this Device's peer to hold a readable participant role and not be
	// authoritatively sync-denied.
	peerID := so.GetPeerID().String()
	readable := slices.ContainsFunc(cfg.GetParticipants(), func(p *sobject.SOParticipantConfig) bool {
		return p.GetPeerId() == peerID && sobject.CanReadState(p.GetRole())
	})
	if !readable {
		return crossSpaceTargetState{
			mounted: true,
			roleOK:  false,
			reason:  "this Device peer lacks read role in target Space",
		}
	}
	if health != nil && sobject.AuthoritativeSyncDenied(cfg, health) {
		return crossSpaceTargetState{
			mounted: true,
			roleOK:  false,
			reason:  "target Space sync access was authoritatively denied",
		}
	}
	return crossSpaceTargetState{
		mounted: true,
		roleOK:  true,
	}
}

// spaceAddressFromEngineID extracts a DevicePolicy SpaceAddress from a Space
// engine ID ("space/<provider>/<account>/<space>").
func spaceAddressFromEngineID(engineID string) (*device_policy.SpaceAddress, bool) {
	ref, ok := space.SharedObjectRefFromEngineId(engineID)
	if !ok {
		return nil, false
	}
	prov := ref.GetProviderResourceRef()
	return &device_policy.SpaceAddress{
		ProviderId: prov.GetProviderId(),
		AccountId:  prov.GetProviderAccountId(),
		SpaceId:    prov.GetId(),
	}, true
}
