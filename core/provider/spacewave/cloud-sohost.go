package provider_spacewave

import (
	"bytes"
	"context"
	"slices"

	"github.com/aperturerobotics/util/backoff"
	cbackoff "github.com/aperturerobotics/util/backoff/cbackoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/seedflight"
	"github.com/s4wave/spacewave/core/sobject"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// maxWriteRetries is the maximum number of retries on 409 write conflicts.
const maxWriteRetries = 3

// cloudSOHostHooks connects state acceptance to persistence, manifests, and telemetry.
type cloudSOHostHooks struct {
	// persistVerifiedStateCache retains accepted state and its configuration history.
	persistVerifiedStateCache func(context.Context, *api.VerifiedSOStateCache, []*sobject.SOConfigChange) error
	// prepareVerifiedStateCache prepares a version-bound atomic cache delta.
	prepareVerifiedStateCache func(context.Context, *api.VerifiedSOStateCache, []*sobject.SOConfigChange) (func(context.Context) error, error)
	// loadedPosition is the conservative prefix covering a cache loaded on mount.
	loadedPosition kvtx.DurabilityPosition
	// readRetainedConfigChange reads a retained configuration change by hash.
	readRetainedConfigChange func(context.Context, []byte) (*sobject.SOConfigChange, error)
	// stateObserved reports each accepted state to sync telemetry.
	stateObserved func(*sobject.SOState)
	// anchor reports that anchor bootstrap is on and the loaded cache passed
	// validateVerifiedAnchor, so hydration may hold its config without content.
	anchor bool
}

// cloudSOHost manages the shared object state via the wsTracker.
type cloudSOHost struct {
	// le is the logger.
	le *logrus.Entry
	// client is the session client for API calls.
	client *SessionClient
	// soID is the shared object ID.
	soID string
	// selfEntityID is the stable entity id for the mounted account.
	selfEntityID string
	// privKey is the session private key for signing.
	privKey crypto.PrivKey
	// peerID is the local peer ID derived from privKey.
	peerID peer.ID
	// sfs is the step factory set for block transforms.
	sfs *block_transform.StepFactorySet
	// tracker is the shared session WebSocket tracker.
	tracker *wsTracker
	// soHost is the SOHost managing the refcount.
	soHost *sobject.SOHost
	// stateCtr contains the current shared object state.
	stateCtr *ccontainer.CContainer[*sobject.SOState]
	// heldCtr contains the authority the host holds: the accepted state in
	// SOHeldHydrated, which setAcceptedState keeps equal to stateCtr, or the
	// verified anchor's config and key epochs in SOHeldAnchorOnly while
	// stateCtr is nil. Set under acceptance and the broadcast lock, or while
	// initializing h. Its zero value holds nothing.
	heldCtr ccontainer.CContainer[*sobject.SOHeld]
	// snapCtr contains the derived SharedObjectStateSnapshot.
	snapCtr *ccontainer.CContainer[sobject.SharedObjectStateSnapshot]
	// lastSeqno tracks the last applied change_log sequence number.
	lastSeqno uint64
	// lastConfigChainHash tracks the last known config chain hash.
	lastConfigChainHash []byte
	// verifiedConfigChainSeqno tracks the seqno of the last verified config chain head.
	verifiedConfigChainSeqno uint64
	// keyEpochs stores the key epochs fetched from the config chain.
	keyEpochs []*sobject.SOKeyEpoch
	// verifiedConfig stores the latest trusted config from the verified chain.
	verifiedConfig *sobject.SharedObjectConfig
	// genesisHash is the hash of the genesis config change entry, pinned on first chain fetch.
	genesisHash []byte
	// persistVerifiedStateCache stores verified SO config state for restart
	// hydration and retains the newly accepted config changes with it.
	persistVerifiedStateCache func(context.Context, *api.VerifiedSOStateCache, []*sobject.SOConfigChange) error
	// prepareVerifiedStateCache encodes a conditional cache write outside acceptMu.
	prepareVerifiedStateCache func(context.Context, *api.VerifiedSOStateCache, []*sobject.SOConfigChange) (func(context.Context) error, error)
	// position is paired with the accepted watched state.
	position kvtx.DurabilityPosition
	// lastPersistPosition is the fixed prefix of the most recent successful persist.
	lastPersistPosition kvtx.DurabilityPosition
	// acceptVersion changes whenever a write releases acceptance, including
	// cloud acknowledgments that leave SOState unchanged. A peer commit that
	// writes nothing keeps it. Written under both acceptMu and bcast; read
	// under either.
	acceptVersion sobject.SOStateVersion
	// readRetainedConfigChange returns a retained config change by hash, or nil.
	readRetainedConfigChange func(context.Context, []byte) (*sobject.SOConfigChange, error)
	// stateObserved projects accepted checkpoint mechanics without owning state.
	stateObserved func(*sobject.SOState)
	// bcast guards state, trusted configuration, and notification snapshots.
	bcast broadcast.Broadcast
	// acceptMu serializes cache acceptance and persistence, never HTTP requests.
	// Take it through lockAccept.
	acceptMu csync.Mutex
	// closed is set once the tracker run ended, after which lockAccept refuses
	// every write. Guarded by acceptMu.
	closed bool
	// peerState is the durable peer snapshot retained across cache-only updates.
	peerState *sobject.SOState
	// pending retains only work accepted locally for cloud publication.
	pending *api.PendingSOPublication
	// laneID is the highest obligation identity the host assigned or loaded.
	// acceptMu guards it after hydration.
	laneID uint64
	// cloudState is the authenticated cloud-delta base, independent of live peers.
	cloudState *sobject.SOState
	// syncer owns this host's block sync and checkpoint lifetime.
	syncer *syncController
	// writeMu serializes local writes to prevent self-nonce conflicts.
	writeMu csync.Mutex
	// configMu serializes configuration writers on the config lane, from
	// signing through the cloud's decision, without holding writeMu.
	configMu csync.Mutex
	// pendingConfig is the object's pending configuration change, or nil.
	// Set through setPendingConfigLocked under acceptMu and bcast after
	// hydration; read under either.
	pendingConfig *api.PendingSOConfigPublication
	// configDeparts is set while a pendingConfig the cloud may hold, one
	// undecided or of unknown outcome, removes the local peer's write
	// access. acceptLocalWrite then refuses new operations, so none is
	// accepted that the cloud would refuse once the change lands, and
	// queueConfig refuses new changes, which would replace the record.
	// Guarded like pendingConfig.
	configDeparts bool
	// configEnded is set once the host's run ended, so a waiter on a
	// pending configuration change stops. Guarded by bcast.
	configEnded bool
	// configRoutine publishes and settles pendingConfig.
	configRoutine *coalescedTriggerRoutine
	// configStep is where configRoutine stands with the undecided
	// pendingConfig, or nil while it drives none. Guarded by bcast.
	configStep *sobject.SOConfigChangeState
	// configRetryNow is set when a retry of the failed step is asked for,
	// and ends configRoutine's wait before the step runs again. Guarded by
	// bcast.
	configRetryNow bool
	// pullRoutine runs coalesced gap-recovery state pulls.
	pullRoutine *coalescedTriggerRoutine
	// stateBacklog holds the inline state the websocket delivered and the
	// state routine has not yet applied.
	stateBacklog soStateBacklog
	// stateRoutine applies stateBacklog off the websocket's read goroutine.
	stateRoutine *coalescedTriggerRoutine
	// pullSeed coordinates concurrent pullState callers (cold seed in
	// Execute, lockFn cold fallback, gap recovery in pullRoutine, write
	// retries, op-queue cold fallback) so they share one in-flight HTTP
	// fetch and observe the same error. Guarded by bcast.
	pullSeed seedflight.Seed
	// chainSeed coordinates concurrent syncConfigChain callers
	// (pullState inline recovery and configChangedRoutine handler)
	// so a single /config-chain fetch covers both verifier triggers.
	// Guarded by bcast.
	chainSeed seedflight.Seed
	// snapDeriver derives SharedObjectStateSnapshot values from stateCtr.
	snapDeriver *routine.RoutineContainer
	// configChangedRoutine runs coalesced config-chain verification.
	configChangedRoutine *coalescedTriggerRoutine
	// ctxCancel cancels the host context on participant removal.
	ctxCancel context.CancelFunc
	// onPeerRevoked is called when a peer is removed from the config chain with
	// RevocationInfo. Called with the revoked peer ID string.
	onPeerRevoked func(peerIDStr string)
	// initialStateErr stores the last verification rejection seen while no
	// accepted state snapshot had been cached yet.
	initialStateErr error
	// anchor lets hydration hold a cache's validated anchor without content.
	// Read only while initializing h.
	anchor bool
}

// newCloudSOHost constructs a new cloudSOHost.
func newCloudSOHost(
	le *logrus.Entry,
	client *SessionClient,
	soID string,
	selfEntityID string,
	tracker *wsTracker,
	privKey crypto.PrivKey,
	peerID peer.ID,
	sfs *block_transform.StepFactorySet,
	verifiedCache *api.VerifiedSOStateCache,
	hooks cloudSOHostHooks,
	syncer *syncController,
) *cloudSOHost {
	// Construct state containers and background routines before exposing the host.
	h := &cloudSOHost{
		le:                        le,
		client:                    client,
		soID:                      soID,
		selfEntityID:              selfEntityID,
		privKey:                   privKey,
		peerID:                    peerID,
		sfs:                       sfs,
		tracker:                   tracker,
		stateCtr:                  ccontainer.NewCContainer[*sobject.SOState](nil),
		snapCtr:                   ccontainer.NewCContainer[sobject.SharedObjectStateSnapshot](nil),
		persistVerifiedStateCache: hooks.persistVerifiedStateCache,
		prepareVerifiedStateCache: hooks.prepareVerifiedStateCache,
		readRetainedConfigChange:  hooks.readRetainedConfigChange,
		stateObserved:             hooks.stateObserved,
		syncer:                    syncer,
		anchor:                    hooks.anchor,
	}
	h.pullRoutine = newCoalescedTriggerRoutine(le, "so-state-pull", h.pullOnTrigger)
	h.stateRoutine = newCoalescedTriggerRoutine(le, "so-inline-state", h.applyStateBacklog)
	h.snapDeriver = newNamedRoutineContainer(le, "so-snapshot-deriver")
	h.snapDeriver.SetRoutine(h.runSnapDeriver)
	h.configChangedRoutine = newCoalescedTriggerRoutine(le, "so-config-chain-verifier", h.handleConfigChanged)
	h.configRoutine = newCoalescedTriggerRoutine(le, "so-config-publish", h.publishPendingConfig)
	h.hydrateVerifiedStateCache(verifiedCache)

	// watchFn returns the stateCtr which is updated by pull-on-notify.
	watchFn := func(ctx context.Context, sharedObjectID string, released func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
		return h.stateCtr, func() {}, nil
	}

	// lockFn acquires the local write mutex and reads from the cached stateCtr.
	// WriteSOState persists accepted local work before peer notification.
	lockFn := func(ctx context.Context, sharedObjectID string) (sobject.SOStateLock, error) {
		// Serialize local writers until their returned state lock is released.
		relLock, err := h.writeMu.Lock(ctx)
		if err != nil {
			return nil, err
		}

		// Read current state from cached stateCtr (kept fresh by pull-on-notify).
		// Fall back to HTTP GET if no cached state yet.
		if err := h.ensureInitialState(ctx, SeedReasonColdSeed); err != nil {
			relLock()
			return nil, errors.Wrap(err, "initial state pull for lock")
		}
		state := h.stateCtr.GetValue()
		if state == nil {
			relLock()
			return nil, errors.New("no state available after pull")
		}

		// Bind the local snapshot to durable acceptance and the acquired write lock.
		initialState := state.Clone()
		writeFn := func(ctx context.Context, state *sobject.SOState, changes ...*sobject.SOConfigChange) error {
			if len(changes) == 0 {
				return h.acceptLocalWrite(ctx, initialState, state)
			}
			if len(changes) != 1 {
				return errors.New("cloud publishes one configuration change per write")
			}
			return h.publishConfigChange(ctx, initialState, state, changes[0])
		}

		return sobject.NewSOStateLock(initialState, writeFn, relLock), nil
	}

	// Pass nil context. SetContext called in Execute.
	// Observe the physical commit before any accepted state becomes visible.
	persist := h.persistVerifiedStateCache
	if persist != nil {
		h.persistVerifiedStateCache = func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
			ctx, receipt := kvtx.WithDurabilityReceipt(ctx)
			if err := persist(ctx, cache, changes); err != nil {
				return err
			}
			h.lastPersistPosition = receipt.Position()
			return nil
		}
	}
	h.position, h.lastPersistPosition = hooks.loadedPosition, hooks.loadedPosition
	h.acceptVersion = sobject.NewSOStateVersion()
	h.soHost = sobject.NewSOHost(nil, watchFn, lockFn, soID, &sobject.SOHostSyncFuncs{
		Capture:       h.capturePeerState,
		PrepareCommit: h.preparePeerCommit,
		History:       h.readConfigHistory,
		Entry:         h.readConfigEntry,
		SubmitConfig:  h.submitConfig,
		Held:          &h.heldCtr,
	})
	return h
}

// attachPublication registers pending work until the returned detach function runs.
func (h *cloudSOHost) attachPublication() func() {
	// Leave hosts without a sync controller unattached.
	if h.syncer == nil {
		return func() {}
	}

	// Retain this host's pending work for its tracker lifetime.
	h.syncer.setPublication(h, h.pending)
	return func() { h.syncer.setPublication(h, nil) }
}

// getProviderSequencer reads the cloud's signing peer for the shared object.
func (h *cloudSOHost) getProviderSequencer(ctx context.Context, soID string) (string, error) {
	return h.client.GetSOSequencer(ctx, soID)
}

// addLocalOperation signs and durably queues an operation through the state host.
func (h *cloudSOHost) addLocalOperation(
	ctx context.Context, le *logrus.Entry, sfs *block_transform.StepFactorySet, key crypto.PrivKey, op []byte,
) (string, *sobject.SOOperationPosition, error) {
	return h.soHost.AddLocalOperation(ctx, le, sfs, key, op)
}

// getHostState reads the current state through the state host's readiness gate.
func (h *cloudSOHost) getHostState(ctx context.Context) (*sobject.SOState, error) {
	return h.soHost.GetHostState(ctx)
}

// readConfigLineage reads the verified lineage through the state host.
func (h *cloudSOHost) readConfigLineage(ctx context.Context, head []byte) ([]*sobject.SOConfigChange, error) {
	return h.soHost.ReadConfigLineage(ctx, head)
}

// newBodyCheckpointer binds body checkpoints to this host's state lifecycle.
func (h *cloudSOHost) newBodyCheckpointer(key crypto.PrivKey, sfs *block_transform.StepFactorySet) *sobject.BodyCheckpointer {
	return sobject.NewBodyCheckpointer(h.soHost, key, sfs, sobject.CheckpointDeadline)
}

// getCachedState reads the accepted state without waiting for host readiness.
func (h *cloudSOHost) getCachedState() *sobject.SOState {
	return h.stateCtr.GetValue()
}

// snapshotVerifiedConfig copies the chain head and epochs under their broadcast lock.
func (h *cloudSOHost) snapshotVerifiedConfig() ([]byte, uint64, []*sobject.SOKeyEpoch) {
	// Read the trusted chain head and its key epochs as one snapshot.
	var hash []byte
	var seqno uint64
	var epochs []*sobject.SOKeyEpoch
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		hash = bytes.Clone(h.lastConfigChainHash)
		seqno = h.verifiedConfigChainSeqno
		epochs = cloneVTSlice(h.keyEpochs)
	})
	return hash, seqno, epochs
}

// withWriteLock serializes fn with local state writers until fn returns.
func (h *cloudSOHost) withWriteLock(ctx context.Context, fn func() error) error {
	// Acquire the context-aware exclusive write lock for the entire callback.
	release, err := h.writeMu.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Run the caller's original write span before releasing the lock.
	return fn()
}

// Execute runs the cloudSOHost lifecycle.
func (h *cloudSOHost) Execute(ctx context.Context) error {
	return h.execute(ctx, nil, nil)
}

// execute subscribes before seeding state and publishes readiness only after
// the caller's initial enrollment has completed under that same subscription.
// started, when set, runs once the host receives events and before it seeds
// state, with the context that ends with the host's run.
func (h *cloudSOHost) execute(ctx context.Context, started func(context.Context), ready func(context.Context) error) error {
	// Keep the host and its notification callback inside one cancellation lifetime.
	ctx, cancel := context.WithCancel(ctx)
	h.ctxCancel = cancel
	defer cancel()

	// Receive notifications for the host's lifetime, applying them on the
	// state routine.
	h.soHost.SetContext(ctx)
	h.stateRoutine.SetContext(ctx)
	defer h.stateRoutine.ClearContext()
	h.tracker.RegisterSOEvents(h.soID, h)
	defer h.tracker.UnregisterSOEvents(h.soID)

	// Attach background work before seeding the first observable snapshot.
	h.pullRoutine.SetContext(ctx)
	defer h.pullRoutine.ClearContext()
	h.snapDeriver.SetContext(ctx, true)
	defer h.snapDeriver.ClearContext()
	h.configChangedRoutine.SetContext(ctx)
	defer h.configChangedRoutine.ClearContext()

	// Drive a pending configuration change loaded on hydrate.
	h.configRoutine.SetContext(ctx)
	defer h.configRoutine.ClearContext()
	h.configRoutine.Trigger()
	if started != nil {
		started(ctx)
	}

	// Reuse the rejoin seed or fetch the first observable state. Cache hydration
	// queues its own background catch-up before these routines start.
	if err := h.awaitInitialState(ctx); err != nil {
		if ctx.Err() != nil {
			return context.Canceled
		}
		return errors.Wrap(err, "initial state pull")
	}
	h.triggerConfigChanged()
	if ready != nil {
		if err := ready(ctx); err != nil {
			return err
		}
	}

	// Retain the registered callback until host cancellation.
	<-ctx.Done()
	return context.Canceled
}

// anchorSeedBackoff spaces the cloud seed retries of a host holding a verified
// anchor, from 250 ms up to 30 s. The jitter spreads the retries of objects
// mounted together, so a recovering cloud sees no synchronized wave.
var anchorSeedBackoff = &backoff.Backoff{
	BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
	Exponential: &backoff.Exponential{
		InitialInterval:     250,
		MaxInterval:         30000,
		RandomizationFactor: 0.5,
	},
}

// awaitInitialState waits for the first accepted state. A host holding
// nothing seeds it from the cloud once, and a failure ends the run as before.
// A host holding a verified anchor stays up while the cloud is unreachable
// or serves a state it refuses: it retries the seed with backoff until either
// the cloud or a peer import accepts content, and fails only on a terminal
// mount error such as lost access.
func (h *cloudSOHost) awaitInitialState(ctx context.Context) error {
	var bo cbackoff.BackOff
	for {
		// Seed, or return the state a peer import already accepted.
		err := h.ensureInitialState(ctx, SeedReasonColdSeed)
		if err == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}

		// Only a held anchor outlasts a failed seed. A refused cloud state,
		// such as one behind the anchor, is no worse than an unreachable
		// cloud, since a peer may still supply content; other terminal
		// errors still end the run.
		if held := h.heldCtr.GetValue(); held == nil || held.Phase != sobject.SOHeldAnchorOnly {
			return err
		}
		if isTerminalSharedObjectMountError(err) && !errors.Is(err, errSharedObjectInitialStateRejected) {
			return err
		}

		// Wait out the backoff, ending early when a peer hydrates the host.
		if bo == nil {
			bo = anchorSeedBackoff.Construct()
		}
		delay := bo.NextBackOff()
		h.le.WithError(err).WithField("retry-in", delay.String()).Warn("cloud seed failed, holding the verified anchor")
		waitCtx, cancel := context.WithTimeout(ctx, delay)
		_, _ = h.stateCtr.WaitValue(waitCtx, nil)
		cancel()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// ensureInitialState populates stateCtr once before read/write/watch paths run.
// If stateCtr already holds a value from an earlier mount-time seed,
// ensureInitialState reuses that snapshot instead of issuing another HTTP GET.
func (h *cloudSOHost) ensureInitialState(ctx context.Context, reason SeedReason) error {
	// Reuse an accepted snapshot or join the existing cold-seed request.
	if h.stateCtr.GetValue() != nil {
		return nil
	}
	if err := h.pullStateSingleflight(ctx, reason); err != nil {
		return err
	}

	// Preserve the verification failure instead of reporting an empty cache.
	if h.stateCtr.GetValue() == nil {
		var initialStateErr error
		h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			initialStateErr = h.initialStateErr
		})
		if initialStateErr != nil {
			return initialStateErr
		}
		return errors.New("no state available after pull")
	}
	return nil
}

// runSnapDeriver watches stateCtr and derives SharedObjectStateSnapshot values into snapCtr.
func (h *cloudSOHost) runSnapDeriver(ctx context.Context) error {
	var prev *sobject.SOState
	for {
		// Wait on the state container's atomic change notification.
		next, err := h.stateCtr.WaitValueChange(ctx, prev, nil)
		if err != nil {
			return err
		}
		prev = next

		// Project each accepted state through the existing participant handle.
		if h.stateObserved != nil {
			h.stateObserved(next)
		}
		h.snapCtr.SetValue(h.newSnapshot(next))
	}
}

// newSnapshot returns a participant handle for state that resolves the config
// of an operation written under an earlier config from the verified history.
func (h *cloudSOHost) newSnapshot(state *sobject.SOState) *sobject.SOStateParticipantHandle {
	snap := h.soHost.NewStateParticipantHandle(h.le, h.sfs, state, h.privKey, h.peerID)
	return snap.WithConfigHistory(func(ctx context.Context, hash []byte) (*sobject.SOConfigChange, error) {
		return h.readConfigEntry(ctx, h.soID, hash)
	})
}

// pullOnTrigger fetches fresh state via HTTP GET after a pull signal.
// With event-carried SO state deltas in place, the only callers that signal
// pullRoutine are gap-recovery paths (inline delta apply failed because the
// cache is behind by more than the cloud retains). Cold seed and write
// retry paths call pullState directly rather than queueing a signal.
func (h *cloudSOHost) pullOnTrigger(ctx context.Context) {
	if err := h.pullStateSingleflight(ctx, SeedReasonGapRecovery); err != nil {
		if ctx.Err() != nil {
			return
		}
		h.le.WithError(err).Warn("failed to pull state on notify")
	}
}

// pullStateSingleflight runs pullState behind seedflight.Seed so concurrent
// callers (cold-seed in Execute, lockFn no-state fallback, gap recovery in
// pullRoutine, write conflict retry, op queue cold fallback) share one
// in-flight HTTP fetch and observe the same outcome. reason tags the fan-out
// origin for the resulting HTTP GET.
func (h *cloudSOHost) pullStateSingleflight(ctx context.Context, reason SeedReason) error {
	return h.pullSeed.Run(ctx, &h.bcast, func(ctx context.Context) error {
		return h.pullState(ctx, reason)
	})
}

// pullState fetches the current state via HTTP GET and updates stateCtr.
// reason tags the fan-out origin on the underlying HTTP request.
func (h *cloudSOHost) pullState(ctx context.Context, reason SeedReason) error {
	// Fetch from the held changelog cursor, falling back when a full snapshot is needed.
	var since uint64
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		since = h.lastSeqno
	})
	msg, err := h.fetchSOState(ctx, since, reason)
	if err != nil {
		return err
	}

	// Apply a delta above the held cursor as an inline update does, and
	// fetch the full snapshot only when the delta cannot apply.
	if msg.GetDelta() != nil && since > 0 {
		err := h.handleStateDelta(ctx, msg)
		if err == nil {
			return nil
		}
		h.le.WithError(err).WithField("since", since).Debug("could not apply delta from state pull, fetching full snapshot")
		if msg, err = h.fetchSOState(ctx, 0, SeedReasonGapRecovery); err != nil {
			return err
		}
	}
	state, lastSeqno, configChain := msg.GetSnapshot(), msg.GetSeqno(), msg.GetConfigChain()
	if state == nil {
		return errors.New("missing snapshot in SOStateMessage")
	}

	// Reject rollback before synchronizing the response's embedded authority.
	if err := h.verifyChangeLogSeqno(lastSeqno); err != nil {
		h.noteInitialStateRejection(
			errors.Wrapf(
				errSharedObjectInitialStateRejected,
				"changelog verification: %v",
				err,
			),
		)
		h.le.WithError(err).Warn("pulled state failed changelog verification, ignoring")
		return nil
	}

	// Verify the response under its authenticated configuration history.
	embeddedChainSynced := h.syncEmbeddedConfigChain(ctx, state, configChain)
	if err := h.verifyPulledState(state); err != nil {
		// With a matching head, fetching more history cannot recover
		// an invalid snapshot.
		if !errors.Is(err, errSOConfigChainChanged) {
			h.noteInitialStateRejection(
				errors.Wrapf(
					errSharedObjectInitialStateRejected,
					"state verification: %v",
					err,
				),
			)
			h.le.WithError(err).Warn("pulled state failed verification, ignoring")
			return nil
		}

		// Resolve a newer head once, then repeat the complete snapshot verification.
		if !embeddedChainSynced {
			if syncErr := h.syncConfigChainSingleflight(ctx, state.GetConfig().GetConfigChainHash()); syncErr != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				h.le.WithError(syncErr).Warn("failed to verify updated config chain for pulled state")
				return nil
			}
		}
		if err := h.verifyPulledState(state); err != nil {
			h.noteInitialStateRejection(errors.Wrapf(errSharedObjectInitialStateRejected, "state verification after config sync: %v", err))
			h.le.WithError(err).Warn("pulled state failed verification after config sync, ignoring")
			return nil
		}
	}

	// Recheck after network work while excluding concurrent peer imports.
	release, err := h.lockAccept(ctx)
	if err != nil {
		return err
	}
	defer release()

	// An inline update or local configuration write can advance state while
	// this HTTP response is in flight. The host then already holds newer
	// state.
	if err := h.verifyChangeLogSeqno(lastSeqno); err != nil {
		return nil
	}
	if err := h.verifyPulledState(state); err != nil {
		// A config chain sync can advance the held head meanwhile. The
		// verifier already signaled the sync, which carries state forward.
		if errors.Is(err, errSOConfigChainChanged) {
			return nil
		}
		return err
	}

	return h.acceptCloudSnapshot(ctx, state, lastSeqno)
}

// noteInitialStateRejection records a rejected cold-seed verification outcome
// so ensureInitialState can return a terminal mount error instead of falling
// back to a generic retryable "no state available after pull" error.
func (h *cloudSOHost) noteInitialStateRejection(err error) {
	// Record failures only until the first state is accepted.
	if err == nil || h.stateCtr.GetValue() != nil {
		return
	}
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		h.initialStateErr = err
	})
}

// soStateSnapshot returns the snapshot of a decoded SOStateMessage and the
// config chain it embeds, refusing a delta.
func soStateSnapshot(msg *api.SOStateMessage) (*sobject.SOState, *sobject.SOConfigChainResponse, error) {
	if msg.GetSnapshot() == nil {
		return nil, nil, errSOStateDeltaResponse
	}
	return msg.GetSnapshot(), msg.GetConfigChain(), nil
}

// fetchSOState pulls the state above since, decodes the response, and waits
// until the block store manifest covers it (awaitLocations).
func (h *cloudSOHost) fetchSOState(ctx context.Context, since uint64, reason SeedReason) (*api.SOStateMessage, error) {
	// Fetch and decode the state.
	msg, err := h.client.ReadSOState(ctx, h.soID, since, reason)
	if err != nil {
		return nil, err
	}

	// Wait for its block locations.
	if err := h.awaitLocations(ctx, msg); err != nil {
		return nil, err
	}
	return msg, nil
}

// checkSOStateMessage requires a state response to carry a snapshot or a
// delta.
func checkSOStateMessage(msg *api.SOStateMessage) error {
	if msg.GetSnapshot() == nil && msg.GetDelta() == nil {
		return errors.New("missing snapshot or delta in SOStateMessage")
	}
	return nil
}

// syncEmbeddedConfigChain verifies a response's embedded chain through the shared fetch coordinator.
func (h *cloudSOHost) syncEmbeddedConfigChain(
	ctx context.Context,
	state *sobject.SOState,
	chain *sobject.SOConfigChainResponse,
) bool {
	// A response without an embedded chain has nothing to verify.
	if state == nil || chain == nil {
		return false
	}

	// Note the head before this sync to detect an advance.
	var prevHash []byte
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		prevHash = h.lastConfigChainHash
	})

	// Verify the chain up to the response's head.
	newHash := state.GetConfig().GetConfigChainHash()
	if err := h.chainSeed.Run(ctx, &h.bcast, func(ctx context.Context) error {
		return h.syncConfigChainResponse(ctx, chain, newHash)
	}); err != nil {
		h.le.WithError(err).Warn("failed to verify embedded config chain from state response")
		return false
	}

	// Check that the verified head matches the response.
	var synced bool
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		synced = bytes.Equal(h.lastConfigChainHash, newHash)
	})

	// The verifier never sees a head advanced here, so wake the config
	// reaction for changes such as a departure handed to this peer.
	if synced && len(prevHash) != 0 && !bytes.Equal(prevHash, newHash) {
		h.triggerConfigChanged()
	}

	return synced
}

// verifyChangeLogSeqno rejects snapshots whose changelog counter goes backwards.
func (h *cloudSOHost) verifyChangeLogSeqno(snapshotSeqno uint64) error {
	var lastSeqno uint64
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		lastSeqno = h.lastSeqno
	})
	if snapshotSeqno < lastSeqno {
		return errors.Errorf("seqno rollback: got %d, last was %d", snapshotSeqno, lastSeqno)
	}
	return nil
}

// verifyPulledState verifies a pulled SOState on the client.
// Checks config chain hash continuity and checkpoint authority. It first
// settles the grants the Cloud still serves from before a removal
// (sobject.SOState.SettleServedGrants), so state must not be shared.
func (h *cloudSOHost) verifyPulledState(state *sobject.SOState) error {
	var held *sobject.SOState
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		held = h.cloudState
		if held == nil && h.pending == nil && h.peerState == nil {
			held = h.stateCtr.GetValue()
		}
	})
	if err := state.SettleServedGrants(held); err != nil {
		return errors.Wrap(err, "settle served grants")
	}
	return h.verifyStateAgainst(state, held, true)
}

// verifyStateAgainst binds signatures and checkpoint progression to the given
// origin. pulled is true for state the Cloud produced, which must be within
// the pending byte caps, and false for state holding this replica's own
// writes, which the caps never refuse (sobject.SOState.Validate).
func (h *cloudSOHost) verifyStateAgainst(state, held *sobject.SOState, pulled bool) error {
	// Snapshot the trusted head before comparing the response.
	var lastConfigHash []byte
	var trustedConfig *sobject.SharedObjectConfig
	var trustedSeqno uint64
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		lastConfigHash = h.lastConfigChainHash
		trustedConfig = h.verifiedConfig
		trustedSeqno = h.verifiedConfigChainSeqno
	})

	// D3/D4: Reject state if its config chain hash differs from the last
	// verified hash. This hash check prevents a malicious server from
	// injecting a participant list that was never verified through the
	// config chain.
	// On first mount (lastConfigChainHash unset), skip this check and let
	// the config chain verifier establish trust.
	configHash := state.GetConfig().GetConfigChainHash()
	if len(lastConfigHash) > 0 && !bytes.Equal(configHash, lastConfigHash) {
		h.triggerConfigChanged()
		return errSOConfigChainChanged
	}

	// Bind authority to the verified configuration, including all participant roles.
	if trustedConfig != nil {
		trustedConfig = trustedConfig.CloneVT()
		trustedConfig.ConfigChainHash = bytes.Clone(lastConfigHash)
		trustedConfig.ConfigChainSeqno = trustedSeqno
		if !sobject.EqualSOConfigs(trustedConfig, state.GetConfig()) {
			return errors.New("cloud state differs from verified configuration")
		}
	}

	// The verified participants authorize each grant this host has not adopted
	// yet, also in a state without a checkpoint, whose keys the first
	// checkpoint uses.
	cfg := state.GetConfig()
	for _, epoch := range state.GetKeyEpochs() {
		heldEpoch := held.GetKeyEpoch(epoch.GetEpoch())
		heldGrants := make(protoVTSet[*sobject.SOGrant], len(heldEpoch.GetGrants()))
		for _, grant := range heldEpoch.GetGrants() {
			if err := heldGrants.add(grant); err != nil {
				return errors.Wrap(err, "index held key epoch grant")
			}
		}
		for _, grant := range epoch.GetGrants() {
			unchanged, err := heldGrants.has(grant)
			if err != nil {
				return errors.Wrapf(err, "compare key epoch %d grant", epoch.GetEpoch())
			}
			if unchanged {
				continue
			}
			if err := grant.ValidateSignature(h.soID, cfg); err != nil {
				return errors.Wrapf(err, "key epoch %d grant", epoch.GetEpoch())
			}
		}
	}

	// An uninitialized cloud object is legal only before a checkpoint has
	// been accepted.
	if state.GetCheckpoint().SizeVT() == 0 {
		if held.GetCheckpoint().SizeVT() != 0 {
			return errors.New("cloud checkpoint rollback")
		}
		return nil
	}

	// Every signature verifies, and the verified participants authorize a
	// checkpoint this host has not adopted yet. Replay authorizes operations
	// under the config each references.
	validate := state.ValidateStored
	if pulled {
		validate = state.Validate
	}
	if err := validate(h.soID); err != nil {
		return err
	}
	if state.GetCheckpoint().EqualVT(held.GetCheckpoint()) {
		return nil
	}
	next, err := state.GetCheckpoint().ValidateAuthority(h.soID, cfg)
	if err != nil {
		return errors.Wrap(err, "checkpoint authority")
	}

	// Never roll back past the accepted checkpoint or replace it at its height.
	prev, err := held.GetCheckpointInner()
	if err != nil {
		return err
	}
	if prev != nil && next.GetHeight() <= prev.GetHeight() {
		return errors.New("cloud checkpoint conflicts with accepted checkpoint")
	}
	return nil
}

// triggerPull queues background refresh after cache hydration or gap recovery.
// Cold-seed and write-retry callers invoke pullState directly to observe its result.
func (h *cloudSOHost) triggerPull() {
	if h.pullRoutine != nil {
		h.pullRoutine.Trigger()
	}
}

// handleStateDelta applies the snapshot or delta of an SOStateMessage, from
// the inline state backlog or a state pull. Snapshots replace stateCtr after
// verifyPulledState succeeds. Deltas are applied entry-by-entry against a
// clone of the cached state and committed atomically with the new lastSeqno.
// Returns an error when the delta cannot be applied (gap, decode failure, or
// verification failure). The caller may fall back to an HTTP pull.
func (h *cloudSOHost) handleStateDelta(ctx context.Context, msg *api.SOStateMessage) error {
	// Serialize the complete inline acceptance with cloud and peer publications.
	release, err := h.lockAccept(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Apply only the response variant supplied by the cloud.
	switch {
	case msg.GetSnapshot() != nil:
		// Verify a complete snapshot before retaining or exposing it.
		snap := msg.GetSnapshot()
		if err := h.verifyChangeLogSeqno(msg.GetSeqno()); err != nil {
			return errors.Wrap(err, "verify inline snapshot seqno")
		}
		if err := h.verifyPulledState(snap); err != nil {
			return errors.Wrap(err, "verify inline snapshot")
		}
		return h.acceptCloudSnapshot(ctx, snap, msg.GetSeqno())

	case msg.GetDelta() != nil:
		// Read the delta and the held base needed to apply it.
		delta := msg.GetDelta()
		entries := delta.GetEntries()
		if len(entries) == 0 {
			return nil
		}

		var (
			cached    *sobject.SOState
			lastSeqno uint64
		)
		h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			cached = h.cloudState
			if cached == nil && h.pending == nil {
				cached = h.stateCtr.GetValue()
			}
			lastSeqno = h.lastSeqno
		})

		// Cold cache: cannot apply a delta without a base snapshot.
		if cached == nil {
			return errors.New("delta arrived before initial snapshot")
		}

		// Gap: events between lastSeqno+1 and since are missing, so the
		// caller recovers with a pull. The held lastSeqno stays, so the pull
		// asks for the missing range and still rejects a rolled-back snapshot.
		since := delta.GetSince()
		if since > lastSeqno {
			return errors.Errorf("delta gap: since=%d, last=%d", since, lastSeqno)
		}

		// Apply the contiguous entries past the held state to an independent
		// snapshot. The cloud may resend entries the state already includes.
		var next *sobject.SOState
		expected := since + 1
		for _, entry := range entries {
			if entry.GetSeqno() != expected {
				return errors.Errorf("delta entry out of order: got=%d, want=%d", entry.GetSeqno(), expected)
			}
			expected++
			if entry.GetSeqno() <= lastSeqno {
				continue
			}
			if next == nil {
				next = cached.Clone()
			}
			if err := applyChangeLogEntry(h.soID, next, entry); err != nil {
				return errors.Wrapf(err, "apply entry seqno=%d", entry.GetSeqno())
			}
		}
		if next == nil {
			return nil
		}

		// Retain only a fully verified result before publishing it.
		if err := h.verifyPulledState(next); err != nil {
			return errors.Wrap(err, "verify state after delta apply")
		}

		return h.acceptCloudSnapshot(ctx, next, entries[len(entries)-1].GetSeqno())
	}
	return nil
}

// applyChangeLogEntry applies a single change_log entry to the cached state.
// The change_data wire format mirrors the cloud's sharedobject DO: 'op' carries
// an SOOperation, 'ops' a PostOpsRequest, 'checkpoint' a PostCheckpointRequest,
// 'sequence' an SOSequenceBatch and 'control' an SOControlBatch. Entries are
// idempotent.
func applyChangeLogEntry(
	sharedObjectID string,
	state *sobject.SOState,
	entry *api.SOStateDeltaEntry,
) error {
	switch entry.GetChangeType() {
	case "ops":
		batch := &api.PostOpsRequest{}
		if err := batch.UnmarshalVT(entry.GetChangeData()); err != nil {
			return err
		}
		for _, op := range batch.GetOperations() {
			if _, err := state.AddOperation(sharedObjectID, op); err != nil {
				return errors.Wrap(err, "add operation")
			}
		}
		return nil

	case "op":
		op := &sobject.SOOperation{}
		if err := op.UnmarshalVT(entry.GetChangeData()); err != nil {
			return errors.Wrap(err, "unmarshal op envelope")
		}
		if _, err := state.AddOperation(sharedObjectID, op); err != nil {
			return errors.Wrap(err, "add operation")
		}
		return nil

	case "checkpoint":
		req := &api.PostCheckpointRequest{}
		if err := req.UnmarshalVT(entry.GetChangeData()); err != nil {
			return errors.Wrap(err, "unmarshal post checkpoint request")
		}
		if req.GetCheckpoint().SizeVT() == 0 {
			return errors.New("post checkpoint request missing checkpoint")
		}
		return errors.Wrap(state.AdoptCheckpoint(sharedObjectID, req.GetCheckpoint()), "adopt checkpoint")

	case "sequence":
		batch := &api.SOSequenceBatch{}
		if err := batch.UnmarshalVT(entry.GetChangeData()); err != nil {
			return errors.Wrap(err, "unmarshal sequence batch")
		}
		for _, record := range batch.GetSequence() {
			if _, err := state.AddSequence(sharedObjectID, record); err != nil {
				return errors.Wrap(err, "add sequence position")
			}
		}
		return nil

	case "control":
		batch := &api.SOControlBatch{}
		if err := batch.UnmarshalVT(entry.GetChangeData()); err != nil {
			return errors.Wrap(err, "unmarshal control batch")
		}
		state.MergeControlMessages(sharedObjectID, batch.GetControl())
		return nil

	default:
		return errors.Errorf("unknown change_type %q", entry.GetChangeType())
	}
}

// acceptLocalWrite durably accepts a local write of base to written for
// publication. Peer imports and cloud snapshots may have moved the accepted
// state since base was read, so the write is rebased onto the current state.
func (h *cloudSOHost) acceptLocalWrite(ctx context.Context, base, written *sobject.SOState) error {
	// Serialize acceptance.
	release, err := h.lockAccept(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Rebase the write onto the current state and verify it.
	current := h.stateCtr.GetValue()
	next, added, err := rebaseLocalWrite(h.soID, base, written, current)
	if err != nil {
		return err
	}
	if h.configDeparts && len(added.GetOperations()) != 0 {
		return errLocalDeparting
	}
	if err := h.verifyStateAgainst(next, current, false); err != nil {
		return err
	}

	// Retain the result for publication.
	checkpoint := !next.GetCheckpoint().EqualVT(current.GetCheckpoint())
	return h.retainPublication(ctx, next, added, checkpoint)
}

// rebaseLocalWrite applies the changes a local write made from base to
// written onto current. It returns the rebased state and the operations and
// control messages the write added. The added operations are this replica's
// own writes, which the pending byte caps never refuse.
func rebaseLocalWrite(sharedObjectID string, base, written, current *sobject.SOState) (*sobject.SOState, *api.PendingSOPublication, error) {
	// Index the base records by body, retaining variants for exact equality.
	baseOps := make(protoVTSet[*sobject.SOOperation], len(base.GetOps()))
	for _, op := range base.GetOps() {
		if err := baseOps.add(op); err != nil {
			return nil, nil, errors.Wrap(err, "index base operation")
		}
	}
	baseControl := make(protoVTSet[*sobject.SOControlMessage], len(base.GetControlMessages()))
	for _, msg := range base.GetControlMessages() {
		if err := baseControl.add(msg); err != nil {
			return nil, nil, errors.Wrap(err, "index base control message")
		}
	}

	// Collect the operations and control messages the write added.
	added := &api.PendingSOPublication{}
	for _, op := range written.GetOps() {
		unchanged, err := baseOps.has(op)
		if err != nil {
			return nil, nil, errors.Wrap(err, "compare operation")
		}
		if !unchanged {
			added.Operations = append(added.Operations, op)
		}
	}
	for _, msg := range written.GetControlMessages() {
		unchanged, err := baseControl.has(msg)
		if err != nil {
			return nil, nil, errors.Wrap(err, "compare control message")
		}
		if !unchanged {
			added.Control = append(added.Control, msg)
		}
	}
	if current == nil || current.EqualVT(base) {
		return written, added, nil
	}

	// Apply each changed field to the current state.
	next := current.Clone()
	if !written.GetCheckpoint().EqualVT(base.GetCheckpoint()) {
		if err := next.AdoptCheckpoint(sharedObjectID, written.GetCheckpoint()); err != nil {
			return nil, nil, err
		}
	}
	for _, op := range added.GetOperations() {
		if _, err := next.AddAcceptedOperation(sharedObjectID, op); err != nil {
			return nil, nil, err
		}
	}
	next.MergeControlMessages(sharedObjectID, added.GetControl())
	for _, epoch := range written.GetKeyEpochs() {
		if !epoch.EqualVT(base.GetKeyEpoch(epoch.GetEpoch())) {
			next.SetKeyEpoch(epoch.CloneVT())
		}
	}
	if !slices.EqualFunc(written.GetInvites(), base.GetInvites(), (*sobject.SOInvite).EqualVT) {
		next.Invites = cloneVTSlice(written.GetInvites())
	}
	return next, added, nil
}

// checkKeyEpochRoom returns sobject.ErrMaxSizeExceeded when posting epoch, which
// adds to or replaces a held epoch, would take the key epochs past
// sobject.MaxKeyEpochsBytes. A writer checks it before it posts, since the
// server and every replica refuse a state over the limit.
func (h *cloudSOHost) checkKeyEpochRoom(epoch *sobject.SOKeyEpoch) error {
	// Read the verified epochs, or the accepted state's on a cold seed that
	// has verified none yet.
	var held []*sobject.SOKeyEpoch
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		held = h.keyEpochs
	})
	if len(held) == 0 && h.stateCtr != nil {
		held = h.stateCtr.GetValue().GetKeyEpochs()
	}
	return sobject.KeyEpochsFit(held, epoch)
}

// applyKeyEpoch updates the cached key-epoch state after a successful write.
func (h *cloudSOHost) applyKeyEpoch(ctx context.Context, epoch *sobject.SOKeyEpoch) {
	// Serialize epoch acceptance with state and authority publications.
	if epoch == nil {
		return
	}
	release, err := h.lockAccept(ctx)
	if err != nil {
		return
	}
	defer release()

	// Prepare epoch and grant changes against current authority after the HTTP wait.
	cache := h.buildVerifiedStateCache()
	if cache == nil {
		return
	}
	cache.KeyEpochs = mergeSOKeyEpochs(cache.KeyEpochs, epoch)
	next := h.stateCtr.GetValue().Clone()
	if next != nil {
		next.SetKeyEpoch(epoch.CloneVT())
		next = h.stateWithVerifiedConfig(next, next.GetConfig())
		if h.peerState != nil {
			cache.PeerState = next.Clone()
		}
	}
	if h.persistVerifiedStateCache != nil {
		if err := h.persistVerifiedStateCache(ctx, cache, nil); err != nil {
			h.le.WithError(err).Warn("failed to retain accepted key epoch")
			return
		}
	}

	// Publish the durable epoch and the state holding it together.
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Adopt the epoch and the state holding it.
		h.keyEpochs = cache.KeyEpochs
		h.peerState = cache.PeerState
		if next != nil {
			h.setAcceptedState(next)
		}

		// Carry the epoch into a held anchor, then notify watchers.
		h.refreshAnchorLocked()
		broadcast()
	})
}

// applyConfigMutation accepts entry, with the invites and key epoch it
// carries, after the cloud committed its config-state post.
//
// The cloud holds the change, so no error it returns matches
// isConfigConflict, and no caller signs and posts the change again.
// A held state that refuses the change, as after a cloud snapshot carried a
// later change first, is settled from the verified config chain.
// Returns sobject.ErrStateWriteUnknown when neither settles it.
func (h *cloudSOHost) applyConfigMutation(
	ctx context.Context,
	entry *sobject.SOConfigChange,
	nextInvites []*sobject.SOInvite,
	epoch *sobject.SOKeyEpoch,
) error {
	// Apply the committed change to the held state.
	err := h.acceptConfigMutation(ctx, entry, nextInvites, epoch, false)
	if err == nil || errors.Is(err, sobject.ErrStateWriteUnknown) {
		return err
	}

	// Accept it from the verified chain, or report it unknown without the
	// refusal's conflict identity.
	if h.acceptConfigFromChain(ctx, entry) == nil {
		return nil
	}
	h.triggerConfigChanged()
	return errors.Wrapf(sobject.ErrStateWriteUnknown, "cloud committed the config change, which did not apply (%v)", err)
}

// acceptConfigMutation is applyConfigMutation. With settle it also records
// the pending configuration change of entry, if still held, as accepted in
// the same cache write and publication.
func (h *cloudSOHost) acceptConfigMutation(
	ctx context.Context,
	entry *sobject.SOConfigChange,
	nextInvites []*sobject.SOInvite,
	epoch *sobject.SOKeyEpoch,
	settle bool,
) error {
	// Serialize with peer imports. Every caller posts the change to the cloud
	// first, so a closed host has a change the cloud committed and the host
	// cannot store: report it as written with an unknown outcome.
	release, err := h.lockAccept(ctx)
	if errors.Is(err, errHostClosed) {
		return errConfigUnapplied
	}
	if err != nil {
		return err
	}
	defer release()

	// Identify the signed transition before comparing it with held authority.
	newHash, err := sobject.HashSOConfigChange(entry)
	if err != nil {
		return errors.Wrap(err, "hash config change")
	}

	// A completed server request may race a peer import or the config chain
	// verifier. Either may already hold this entry and its successors.
	// Never regress held authority, which an anchor holds without content.
	retained, err := h.readConfigEntry(ctx, h.soID, newHash)
	if err != nil {
		return err
	}
	if retained != nil {
		return h.settleHeldConfig(ctx, settle, newHash)
	}
	if current := h.heldCtr.GetValue().GetState(); current != nil {
		if bytes.Equal(current.GetConfig().GetConfigChainHash(), newHash) {
			return h.settleHeldConfig(ctx, settle, newHash)
		}
		if _, err := sobject.VerifyConfigChange(h.soID, current.GetConfig(), entry); err != nil {
			return err
		}
	}

	// Derive the next effective head and this peer's remaining membership.
	nextCfg := entry.GetConfig().CloneVT()
	nextCfg.ConfigChainHash = bytes.Clone(newHash)
	nextCfg.ConfigChainSeqno = entry.GetConfigSeqno()
	localPeerIDStr := h.peerID.String()
	var localFound bool
	for _, participant := range nextCfg.GetParticipants() {
		if participant.GetPeerId() == localPeerIDStr {
			localFound = true
			break
		}
	}

	// Construct the complete cache update before changing held state.
	next := h.stateWithVerifiedConfig(h.stateCtr.GetValue(), nextCfg)
	cache := h.buildVerifiedStateCache()
	if cache == nil {
		cache = &api.VerifiedSOStateCache{}
	}
	cache.CurrentConfig = nextCfg.CloneVT()
	cache.VerifiedConfigChainHash = bytes.Clone(newHash)
	cache.VerifiedConfigChainSeqno = entry.GetConfigSeqno()
	if epoch != nil {
		cache.KeyEpochs = mergeSOKeyEpochs(cache.KeyEpochs, epoch)
	}
	if settle {
		cache.PendingConfig = settledConfig(h.pendingConfig, newHash, api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED)
	}

	// Carry the new invites and the epoch into the next state.
	if next != nil {
		if nextInvites != nil {
			next.Invites = cloneVTSlice(nextInvites)
		}
		if epoch != nil {
			next.SetKeyEpoch(epoch.CloneVT())
		}
		if h.peerState != nil {
			cache.PeerState = next.Clone()
		}
	}

	// Persist the cache and the new entry before publishing them. A failed
	// persist may have stored them, so it ends the host.
	if h.persistVerifiedStateCache != nil {
		if err := h.persistVerifiedStateCache(ctx, cache, []*sobject.SOConfigChange{entry}); err != nil {
			return h.persistUnknown(err)
		}
	}

	// State, history and trusted metadata become visible together after persistence.
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Commit the verified fields.
		h.verifiedConfig = cache.CurrentConfig
		h.lastConfigChainHash = cache.VerifiedConfigChainHash
		h.verifiedConfigChainSeqno = cache.VerifiedConfigChainSeqno
		h.keyEpochs = cache.KeyEpochs
		h.peerState = cache.PeerState
		h.setPendingConfigLocked(cache.PendingConfig)

		// Publish the state or the held anchor, then notify watchers.
		if next != nil {
			h.setAcceptedState(next)
		}
		h.refreshAnchorLocked()
		broadcast()
	})

	// A peer removed from the object stops hosting it.
	if !localFound && h.ctxCancel != nil {
		h.ctxCancel()
	}
	return nil
}

// AccessSharedObjectState returns the raw SOState container.
func (h *cloudSOHost) AccessSharedObjectState(ctx context.Context, released func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
	return h.soHost.GetSOStateCtr(ctx, released)
}

// AccessSharedObjectSnapshot returns the derived SharedObjectStateSnapshot container.
func (h *cloudSOHost) AccessSharedObjectSnapshot() ccontainer.Watchable[sobject.SharedObjectStateSnapshot] {
	return h.snapCtr
}

// triggerConfigChanged sends a non-blocking signal to the config chain verifier.
func (h *cloudSOHost) triggerConfigChanged() {
	if h.configChangedRoutine != nil {
		h.configChangedRoutine.Trigger()
	}
}

// handleConfigChanged fetches and verifies the config chain after a config change notification.
func (h *cloudSOHost) handleConfigChanged(ctx context.Context) {
	// Read state and last hash atomically to avoid split-state-read.
	var newHash []byte
	var newSeqno uint64
	var changed bool
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		state := h.stateCtr.GetValue()
		if state != nil {
			newHash = state.GetConfig().GetConfigChainHash()
			newSeqno = state.GetConfig().GetConfigChainSeqno()
		}
		changed = shouldSyncVerifiedConfigChain(
			newHash,
			newSeqno,
			h.lastConfigChainHash,
			h.verifiedConfigChainSeqno,
		)
	})

	// Join the existing verifier request when the observed head is newer.
	if changed {
		if err := h.syncConfigChainSingleflight(ctx, newHash); err != nil {
			if ctx.Err() != nil {
				return
			}
			h.le.WithError(err).Warn("failed to sync config chain")
			return
		}
	}

	// Commit a departure the verified head hands to this peer, promoting this
	// account's other peers so any of its sessions can sign afterward.
	var promote []string
	for _, p := range h.stateCtr.GetValue().GetConfig().GetParticipants() {
		if p.GetEntityId() == h.selfEntityID && p.GetPeerId() != h.peerID.String() {
			promote = append(promote, p.GetPeerId())
		}
	}
	if _, err := sobject.CompleteSOOwnershipTransfer(ctx, h.soHost, h.privKey, promote...); err != nil && ctx.Err() == nil {
		h.le.WithError(err).Warn("failed to complete ownership transfer")
	}
}

// syncConfigChainSingleflight runs syncConfigChain behind chainSeed so the
// pullState inline recovery and the configChangedRoutine handler share one
// in-flight /config-chain fetch and observe the same outcome. Both callers
// drive verification toward the latest hash on the cached SOState. Collisions
// across slightly different hashes are benign because the next config_changed
// signal will trigger another sync if the verifier is still behind.
func (h *cloudSOHost) syncConfigChainSingleflight(ctx context.Context, newHash []byte) error {
	return h.chainSeed.Run(ctx, &h.bcast, func(ctx context.Context) error {
		return h.syncConfigChain(ctx, newHash)
	})
}

// syncConfigChain fetches and verifies the latest config chain for the given hash.
func (h *cloudSOHost) syncConfigChain(ctx context.Context, newHash []byte) error {
	// Fetch history only when the response advertises a configuration head.
	if len(newHash) == 0 {
		return nil
	}

	// Fetch the server's config chain.
	chainData, err := h.client.GetConfigChain(ctx, h.soID)
	if err != nil {
		return errors.Wrap(err, "fetch config chain")
	}

	// Verify the decoded history through the shared response acceptance path.
	resp := &sobject.SOConfigChainResponse{}
	if err := resp.UnmarshalVT(chainData); err != nil {
		return errors.Wrap(err, "parse config chain response")
	}
	return h.syncConfigChainResponse(ctx, resp, newHash)
}

// syncConfigChainResponse verifies pinned chain continuity and records the resulting authority.
func (h *cloudSOHost) syncConfigChainResponse(
	ctx context.Context,
	resp *sobject.SOConfigChainResponse,
	newHash []byte,
) error {
	// Verify the chain from genesis.
	entries := resp.GetConfigChanges()
	if err := sobject.VerifyConfigChain(h.soID, entries); err != nil {
		return errors.Wrap(err, "verify config chain")
	}
	if len(entries) == 0 {
		return nil
	}

	// Serialize trusted head and durable lineage updates with peer imports.
	release, err := h.lockAccept(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()

	// D5: Pin genesis hash on first chain fetch. On subsequent fetches,
	// verify the genesis entry has not been replaced (chain replacement attack).
	genesisEntryHash, err := sobject.HashSOConfigChange(entries[0])
	if err != nil {
		return errors.Wrap(err, "hash genesis config change")
	}
	var genesisHash []byte
	var genesisMismatch bool
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		genesisHash = bytes.Clone(h.genesisHash)
		if len(genesisHash) == 0 {
			genesisHash = bytes.Clone(genesisEntryHash)
		}
		genesisMismatch = !bytes.Equal(genesisEntryHash, genesisHash)
	})
	if genesisMismatch {
		if h.ctxCancel != nil {
			h.ctxCancel()
		}
		return errors.New("genesis config change hash mismatch, possible chain replacement attack")
	}

	// D6: Verify the state's config_chain_hash matches the hash of the
	// last chain entry. Prevents the server from acknowledging a chain
	// but serving state derived from a different (forked) chain.
	lastEntryHash, err := sobject.HashSOConfigChange(entries[len(entries)-1])
	if err != nil {
		return errors.Wrap(err, "hash last config chain entry")
	}
	if !bytes.Equal(lastEntryHash, newHash) {
		return errors.New("config chain hash mismatch: state hash does not match last chain entry")
	}

	// Refuse stale cloud history after a newer peer head has been accepted.
	lastEntry := entries[len(entries)-1]
	if lastEntry.GetConfigSeqno() < h.verifiedConfigChainSeqno {
		return nil
	}
	if lastEntry.GetConfigSeqno() == h.verifiedConfigChainSeqno && len(h.lastConfigChainHash) != 0 && !bytes.Equal(newHash, h.lastConfigChainHash) {
		return errors.New("config chain conflicts with accepted head")
	}

	// Pin the accepted intermediate head as well as genesis to reject later forks.
	if len(h.lastConfigChainHash) != 0 {
		var extendsHeld bool
		for _, entry := range entries {
			if entry.GetConfigSeqno() != h.verifiedConfigChainSeqno {
				continue
			}
			hash, err := sobject.HashSOConfigChange(entry)
			if err != nil {
				return err
			}
			extendsHeld = bytes.Equal(hash, h.lastConfigChainHash)
			break
		}
		if !extendsHeld {
			return errors.New("cloud configuration history does not extend held checkpoint")
		}
	}

	// Prepare the complete durable configuration checkpoint.
	latestConfig := lastEntry.GetConfig().CloneVT()
	latestConfig.ConfigChainHash = bytes.Clone(newHash)
	latestConfig.ConfigChainSeqno = lastEntry.GetConfigSeqno()
	cache := &api.VerifiedSOStateCache{
		GenesisHash:              genesisHash,
		VerifiedConfigChainHash:  bytes.Clone(newHash),
		VerifiedConfigChainSeqno: entries[len(entries)-1].GetConfigSeqno(),
		KeyEpochs:                cloneVTSlice(resp.GetKeyEpochs()),
		PeerState:                h.peerState.Clone(),
		// The record replaces the stored one whole, so carry the pending
		// publication and the cloud-delta base this sync leaves alone.
		PendingPublication: h.pending.CloneVT(),
		CloudState:         h.cloudState.Clone(),
		CloudSequence:      h.lastSeqno,
	}
	if cache.PendingConfig, err = settleConfigFromChain(h.pendingConfig, entries); err != nil {
		return err
	}
	if latestConfig != nil {
		cache.CurrentConfig = latestConfig.CloneVT()
	}

	// Project configuration-only changes immediately, including local revocation.
	nextState := h.stateWithVerifiedConfig(h.stateCtr.GetValue(), latestConfig)
	if h.peerState != nil {
		cache.PeerState = nextState.Clone()
	}

	// Commit verified lineage before making the new authority observable.
	if h.persistVerifiedStateCache != nil {
		if err := h.persistVerifiedStateCache(ctx, cache, entries); err != nil {
			return errors.Wrap(err, "persist verified config chain")
		}
	}

	// Store epochs and update the last known config chain hash.
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Adopt the verified peer state and projected state.
		h.genesisHash = cache.GenesisHash
		h.peerState = cache.PeerState
		if nextState != nil {
			h.setAcceptedState(nextState)
		}

		// Record the verified chain head.
		h.lastConfigChainHash = bytes.Clone(newHash)
		h.verifiedConfigChainSeqno = entries[len(entries)-1].GetConfigSeqno()

		// Publish the epochs, latest configuration and the pending
		// change's settlement to waiters.
		h.keyEpochs = cloneVTSlice(resp.GetKeyEpochs())
		if latestConfig != nil {
			h.verifiedConfig = latestConfig.CloneVT()
		}
		h.setPendingConfigLocked(cache.PendingConfig)
		h.refreshAnchorLocked()
		broadcast()
	})
	release()
	release = nil

	// Check if local peer is still in the participant list.
	localPeerIDStr := h.peerID.String()
	var localFound bool
	var localIsOwner bool
	for _, p := range latestConfig.GetParticipants() {
		if p.GetPeerId() == localPeerIDStr {
			localFound = true
			localIsOwner = sobject.IsOwner(p.GetRole())
			break
		}
	}
	if !localFound {
		if sobject.CanReadState(
			readableParticipantRoleForEntity(latestConfig, h.selfEntityID),
		) {
			return nil
		}
		if h.ctxCancel != nil {
			h.ctxCancel()
		}
		return sobject.ErrNotParticipant
	}

	// A peer that may sign grants replaces the key a removed reader holds.
	// Every such peer computes the need for rotation from the verified
	// chain and the epochs, so a peer that loses a concurrent rotation sees
	// the new epoch on its next pull and stops.
	mayGrant := localIsOwner || latestConfig.VotingWeight(localPeerIDStr) != 0
	if mayGrant && (sobject.NeedsKeyRotation(entries, resp.GetKeyEpochs()) || sobject.NeedsPQKeyRotation(entries, resp.GetKeyEpochs())) {
		h.rotateKeyOnRevocation(ctx, latestConfig, entries)
	}

	// Client-side revocation enforcement: scan recent config chain entries for
	// REMOVE_PARTICIPANT changes with RevocationInfo and notify via callback.
	if h.onPeerRevoked != nil {
		for _, entry := range entries {
			if entry.GetChangeType() != sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT {
				continue
			}
			revInfo := entry.GetRevocationInfo()
			if revInfo == nil {
				continue
			}

			// Determine which peer was removed by diffing this entry's config
			// against the previous entry's config.
			if entry.GetConfigSeqno() == 0 {
				continue
			}
			if entry.GetConfigSeqno() > uint64(len(entries)) {
				continue
			}
			prevIdx := int(entry.GetConfigSeqno()) - 1 //nolint:gosec // the preceding sequence bound makes this a valid slice-index conversion.
			if prevIdx < 0 || prevIdx >= len(entries) {
				continue
			}
			prevPeers := entries[prevIdx].GetConfig().GetParticipants()
			currPeers := entry.GetConfig().GetParticipants()
			currSet := make(map[string]struct{}, len(currPeers))
			for _, p := range currPeers {
				currSet[p.GetPeerId()] = struct{}{}
			}
			for _, p := range prevPeers {
				if _, ok := currSet[p.GetPeerId()]; !ok {
					h.le.WithField("revoked-peer", p.GetPeerId()).
						WithField("reason", revInfo.GetReason().String()).
						Info("peer revoked via config chain")
					h.onPeerRevoked(p.GetPeerId())
				}
			}
		}
	}
	return nil
}

// rotateKeyOnRevocation grants a new transform key to the readers of cfg as
// the epoch after the held ones, and posts it. Old epochs stay on the server
// so remaining readers can decrypt history. A removed reader cannot decrypt
// content written under the new key. When another peer posts the same epoch
// first, the server refuses this one and the next pull adopts the other.
func (h *cloudSOHost) rotateKeyOnRevocation(ctx context.Context, cfg *sobject.SharedObjectConfig, configChain []*sobject.SOConfigChange) {
	// Snapshot the current epoch.
	var currentEpoch uint64
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if len(h.keyEpochs) != 0 {
			currentEpoch = h.keyEpochs[len(h.keyEpochs)-1].GetEpoch()
		}
	})

	// Register verified PeerKeyBundles from the config chain so PQ-capable
	// participants receive X-Wing KEM-wrapped grants.
	resolver := peer.NewMemoryKeyResolver()
	if err := sobject.RegisterConfigChainBundles(resolver, configChain); err != nil {
		h.le.WithError(err).Warn("failed to register config chain key bundles for rotation")
	}

	// Build the new encryption epoch and authorized recovery envelopes.
	transformConf, epoch, err := sobject.RotateTransformKeyWithResolver(
		h.privKey,
		resolver,
		h.soID,
		cfg.GetParticipants(),
		currentEpoch,
		cfg.GetConfigChainSeqno(),
	)
	if err != nil {
		h.le.WithError(err).Warn("failed to rotate transform key")
		return
	}

	// Publish the epoch with its recovery envelopes.
	if err := h.publishKeyEpoch(ctx, cfg, transformConf, epoch); err != nil {
		if ctx.Err() == nil {
			h.le.WithError(err).Warn("failed to publish rotated key epoch")
		}
		return
	}
	h.le.WithField("epoch", epoch.GetEpoch()).Info("key rotation complete after participant revocation")
}

// publishKeyEpoch posts epoch, which grants transformConf to the readers of
// cfg, with its recovery envelopes, then applies it to the accepted state. The
// server admits one epoch per number, so a refused post publishes nothing.
func (h *cloudSOHost) publishKeyEpoch(
	ctx context.Context,
	cfg *sobject.SharedObjectConfig,
	transformConf *block_transform.Config,
	epoch *sobject.SOKeyEpoch,
) error {
	// Refuse an epoch that outgrows the key epochs a state holds.
	if err := h.checkKeyEpochRoom(epoch); err != nil {
		return err
	}

	// Build the recovery envelopes for the epoch's key.
	recoveryEnvelopes, err := buildSORecoveryEnvelopes(
		ctx,
		h.client,
		h.soID,
		cfg,
		epoch.GetEpoch(),
		&sobject.SOGrantInner{TransformConf: transformConf},
	)
	if err != nil {
		return errors.Wrap(err, "build recovery envelopes")
	}

	// Post the new epoch to the server.
	if err := h.client.PostKeyEpoch(ctx, h.soID, epoch, recoveryEnvelopes); err != nil {
		return errors.Wrap(err, "post key epoch")
	}

	// Project the successful rotation into the accepted local state.
	h.applyKeyEpoch(ctx, epoch)
	return nil
}

// rotateOwnerKeyEpoch issues the key epoch after the held ones on the owner's
// request, with a current grant for every reader of the config the server and
// this host both hold. It changes no participant. See
// sobject.PlanOwnerKeyRotation for the invariants.
func (h *cloudSOHost) rotateOwnerKeyEpoch(ctx context.Context) (*sobject.SOKeyEpoch, error) {
	// Read and verify the server's config chain.
	resp, head, err := h.fetchConfigChain(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "fetch config chain")
	}
	entries := resp.GetConfigChanges()
	if err := sobject.VerifyConfigChain(h.soID, entries); err != nil {
		return nil, errors.Wrap(err, "verify config chain")
	}

	// Rotate only against the config this host accepted.
	state, err := h.soHost.GetHostState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "get shared object state")
	}
	if !bytes.Equal(head, state.GetConfig().GetConfigChainHash()) {
		return nil, sobject.ErrKeyRotationRaced
	}

	// Apply the head entry's config stamped with its own hash and seqno, so
	// the epoch and the recovery envelopes bind the verified head.
	cfg, err := configWithConfigChangeHash(entries[len(entries)-1])
	if err != nil {
		return nil, errors.Wrap(err, "config chain head")
	}
	if !bytes.Equal(cfg.GetConfigChainHash(), head) {
		return nil, sobject.ErrKeyRotationRaced
	}

	// Refuse when the server's newest key epoch differs from the accepted
	// state's, or from the epochs this host verified with a config chain: a
	// cold seed holds no verified epochs yet, so only held ones are compared.
	// Another writer rotated since this host synced.
	serverEpoch, serverHeld := newestKeyEpoch(resp.GetKeyEpochs())
	stateEpoch, stateHeld := newestKeyEpoch(state.GetKeyEpochs())
	if serverHeld != stateHeld || serverEpoch != stateEpoch {
		return nil, sobject.ErrKeyRotationRaced
	}
	if hostEpoch, hostHeld := newestKeyEpoch(h.GetKeyEpochs()); hostHeld && hostEpoch != serverEpoch {
		return nil, sobject.ErrKeyRotationRaced
	}

	// Register verified PeerKeyBundles so PQ participants get KEM grants.
	resolver := peer.NewMemoryKeyResolver()
	if err := sobject.RegisterConfigChainBundles(resolver, entries); err != nil {
		return nil, errors.Wrap(err, "register config chain key bundles")
	}

	// Seal and check the epoch after the server's newest one.
	transformConf, epoch, err := sobject.PlanOwnerKeyRotation(h.privKey, resolver, h.soID, cfg, serverEpoch)
	if err != nil {
		return nil, err
	}
	if err := sobject.KeyEpochsFit(resp.GetKeyEpochs(), epoch); err != nil {
		return nil, err
	}

	// Publish it.
	if err := h.publishKeyEpoch(ctx, cfg, transformConf, epoch); err != nil {
		return nil, err
	}
	h.le.WithField("epoch", epoch.GetEpoch()).Info("owner rotated the space key")
	return epoch, nil
}

// newestKeyEpoch returns the highest epoch number in epochs and whether
// any epoch is present.
func newestKeyEpoch(epochs []*sobject.SOKeyEpoch) (uint64, bool) {
	var newest uint64
	for _, epoch := range epochs {
		newest = max(newest, epoch.GetEpoch())
	}
	return newest, len(epochs) != 0
}

// GetKeyEpochs returns the current key epochs.
func (h *cloudSOHost) GetKeyEpochs() []*sobject.SOKeyEpoch {
	var epochs []*sobject.SOKeyEpoch
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		epochs = h.keyEpochs
	})
	return epochs
}

// GetSOHost returns the underlying SOHost for SharedObject's public host interface.
func (h *cloudSOHost) GetSOHost() *sobject.SOHost {
	return h.soHost
}

// captureVerifiedStateCache retains immutable accepted fields without cloning
// their records. Every acceptance replaces these fields; callers clone before
// mutation and outside the acceptance writer.
func (h *cloudSOHost) captureVerifiedStateCache() *api.VerifiedSOStateCache {
	var cache *api.VerifiedSOStateCache
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		cache = h.verifiedStateCacheLocked()
	})
	return cache
}

// verifiedStateCacheLocked returns the accepted fields of a host that has
// verified a config chain, or nil. The caller holds the broadcast lock.
func (h *cloudSOHost) verifiedStateCacheLocked() *api.VerifiedSOStateCache {
	if len(h.lastConfigChainHash) == 0 {
		return nil
	}
	config := h.verifiedConfig
	if config == nil {
		config = h.stateCtr.GetValue().GetConfig()
	}
	return &api.VerifiedSOStateCache{
		GenesisHash: h.genesisHash, VerifiedConfigChainHash: h.lastConfigChainHash,
		VerifiedConfigChainSeqno: h.verifiedConfigChainSeqno, KeyEpochs: h.keyEpochs,
		CurrentConfig: config, PeerState: h.peerState, PendingPublication: h.pending,
		CloudState: h.cloudState, CloudSequence: h.lastSeqno, PendingConfig: h.pendingConfig,
	}
}

// buildVerifiedStateCache copies accepted fields for mutation and persistence.
func (h *cloudSOHost) buildVerifiedStateCache() *api.VerifiedSOStateCache {
	return cloneVerifiedStateCache(h.captureVerifiedStateCache())
}

// shouldSyncVerifiedConfigChain returns true when the verified local chain is
// missing or behind the current SO state snapshot.
func shouldSyncVerifiedConfigChain(
	currentHash []byte,
	currentSeqno uint64,
	verifiedHash []byte,
	verifiedSeqno uint64,
) bool {
	// Sync when a current head exists and the verified head is missing, older,
	// or a different head at the same seqno.
	if len(currentHash) == 0 {
		return false
	}
	if len(verifiedHash) == 0 {
		return true
	}
	if currentSeqno > verifiedSeqno {
		return true
	}
	if currentSeqno < verifiedSeqno {
		return false
	}
	return !bytes.Equal(currentHash, verifiedHash)
}

// hydrateVerifiedStateCache loads persisted verified SO config state into memory.
func (h *cloudSOHost) hydrateVerifiedStateCache(cache *api.VerifiedSOStateCache) {
	// Preserve an empty host when no durable checkpoint exists.
	if cache == nil {
		return
	}

	// Restore a valid snapshot even when its participant projection is reordered.
	h.peerState = cache.GetPeerState().Clone()
	h.cloudState = cache.GetCloudState().Clone()
	h.lastSeqno = cache.GetCloudSequence()

	// Restore the pending change, then the pending work in this run's form.
	// Lane identities assigned from here stay above the change's
	// prerequisite. A conversion that assigns new identities, as after
	// publication lanes were off, makes the change wait for all of them,
	// since all of it was accepted before the change. The raised prerequisite
	// persists with the next cache write; until then a remount converts the
	// same stored work and raises it again.
	h.setPendingConfigLocked(hydratedConfig(cache.GetPendingConfig()))
	stored := cache.GetPendingPublication().CloneVT()
	h.laneID = max(h.laneID, h.pendingConfig.GetPrerequisiteLane(), maxLaneID(stored.GetLanes()))
	assigned := h.laneID
	h.pending = h.pendingForm(stored)
	if h.laneID != assigned && configUndecided(h.pendingConfig) {
		h.pendingConfig.PrerequisiteLane = h.laneID
	}

	// ValidateStored allows an already-persisted local cache over the pending
	// byte caps to still restore offline and checkpoint down.
	if h.peerState != nil && sobject.EqualSOConfigs(h.peerState.GetConfig(), cache.GetCurrentConfig()) && h.peerState.ValidateStored(h.soID) == nil {
		h.setAcceptedState(h.peerState.Clone())
		h.triggerPull()
	}

	// Restore the exact signed lineage and encryption epochs independently of order.
	h.genesisHash = bytes.Clone(cache.GetGenesisHash())
	h.lastConfigChainHash = bytes.Clone(cache.GetVerifiedConfigChainHash())
	h.verifiedConfigChainSeqno = cache.GetVerifiedConfigChainSeqno()
	h.keyEpochs = cloneVTSlice(cache.GetKeyEpochs())
	if cache.GetCurrentConfig().SizeVT() != 0 {
		h.verifiedConfig = cache.GetCurrentConfig().CloneVT()
	}

	// Hold a validated anchor without content as authority alone, so peers can
	// hydrate the host before the cloud answers. Its key epochs must verify
	// under its config, or the record is not trusted and the host starts cold.
	if !h.anchor || h.stateCtr.GetValue() != nil || h.verifiedConfig == nil {
		return
	}
	anchor := h.anchorState()
	if err := anchor.Validate(h.soID); err != nil {
		h.le.WithError(err).Warn("verified anchor holds invalid key epochs, starting cold")
		return
	}
	h.heldCtr.SetValue(&sobject.SOHeld{State: anchor, Phase: sobject.SOHeldAnchorOnly})
}

// cloneVerifiedStateCache copies mutable metadata and state slices, sharing
// immutable signed state records just as SOState.Clone does.
func cloneVerifiedStateCache(cache *api.VerifiedSOStateCache) *api.VerifiedSOStateCache {
	// A missing cache copies to a missing cache.
	if cache == nil {
		return nil
	}

	// Copy the metadata, then share the signed records of both states.
	metadata := *cache
	metadata.PeerState, metadata.CloudState = nil, nil
	next := metadata.CloneVT()
	next.PeerState, next.CloudState = cache.PeerState.Clone(), cache.CloudState.Clone()
	return next
}

// vtMessage is a protocol message the sets below index and compare.
type vtMessage[T any] interface {
	comparable
	// MarshalVT encodes the message into its set key.
	MarshalVT() ([]byte, error)
	// EqualVT reports whether two messages hold equal fields.
	EqualVT(T) bool
}

// protoVTSet indexes protocol messages by their encoded body and confirms each
// membership with EqualVT, which also tells a nil message from an empty one.
type protoVTSet[T vtMessage[T]] map[string][]T

// add records m under its encoded body.
func (s protoVTSet[T]) add(m T) error {
	// Encode m and append it to the bucket of its body.
	encoded, err := m.MarshalVT()
	if err != nil {
		return err
	}
	key := string(encoded)
	s[key] = append(s[key], m)
	return nil
}

// has reports whether the set holds a message equal to m.
func (s protoVTSet[T]) has(m T) (bool, error) {
	encoded, err := m.MarshalVT()
	if err != nil {
		return false, err
	}
	for _, held := range s[string(encoded)] {
		if held.EqualVT(m) {
			return true, nil
		}
	}
	return false, nil
}
