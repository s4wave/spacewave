package kvtx

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/ulid"
	pkg_errors "github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/coord"
	coord_inmem "github.com/s4wave/spacewave/db/coord/inmem"
	"github.com/s4wave/spacewave/db/kvtx"
	hstore "github.com/s4wave/spacewave/db/store"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// StatsFn returns storage usage statistics for a volume.
type StatsFn func(ctx context.Context) (*volume.StorageStats, error)

// volumeCoordinator promotes coordination operations without exposing their implementation.
type volumeCoordinator interface {
	coord.Coordinator
}

// Volume implements a key-value volume.
type Volume struct {
	// volumeID is the volume id.
	volumeID string
	// Store is the hydra store.
	hstore.Store
	// volumeCoordinator coordinates direct multi-writer ObjectStore access.
	volumeCoordinator
	// Peer indicates the volume has a peer identity.
	peer.Peer
	// kvtxStore is the underlying kvtx store.
	kvtxStore kvtx.Store
	// boundReads reports whether kvtxStore honors kvtx.WithBoundReads, so
	// an upkeep transaction may hold the writer for a bounded rerun.
	boundReads bool
	// kvKey is the underlying kvkey.
	kvKey *store_kvkey.KVKey
	// procID identifies this process's reader pins and stages and is unique
	// per open.
	procID string
	// clock returns the time log pages, leases and the grace period are
	// read on, nil for time.Now.
	clock func() time.Time
	// statsFn returns storage stats, may be nil.
	statsFn StatsFn
	// statsBcast wakes watchers when storage stats may have changed.
	statsBcast broadcast.Broadcast
	// genBcast wakes writers waiting for the generation to move, as
	// retrySwept describes, and keepers is the count of callers that keep
	// collecting, as KeepCollecting describes. A change of either is
	// broadcast on genBcast.
	genBcast broadcast.Broadcast
	keepers  atomic.Int32
	// closeFn is the close func, may be nil.
	closeFn func() error
	// deleteFn removes the backing store after Close, may be nil.
	deleteFn func() error
	// collector frees what no held named root reaches, nil without atomic
	// commits.
	collector *block_gc.Collector
	// settled caches that the Volume's generation is Settled, so later
	// transactions read no state to learn it and reads hide no block, as
	// hideAbsent describes. A reopen clears it, as settledFlag describes.
	settled settledFlag
	// hidesNone is set when the Volume opened Open with frees off and no
	// parked block, or a reopen committed with frees off: only a free parks
	// a block and only the settle moves the generation on, and both run only
	// with frees on, so no read hides a block until the Volume opens again,
	// as hideAbsent describes.
	hidesNone atomic.Bool
	// adoptMu runs one adoption of this Volume at a time. A caller waits its
	// turn under its own context, so it can leave while the background
	// adoption, which runs until Close, holds the turn.
	adoptMu csync.Mutex
	// atomic is set when the store commits transactions atomically. The
	// Volume's liveness, roots, pins and stages need atomic commits.
	atomic bool
	// ordered flushes direct atomic writes committed with write ordering, may
	// be nil.
	ordered kvtx.OrderedCommitStore
	// readOnly is set when the store refuses every write transaction: the
	// Volume then writes nothing on its own, neither at open nor in the
	// background, and its audit records no holes.
	readOnly bool
	// closeBcast guards the closing, closed, and closeErr state below.
	closeBcast broadcast.Broadcast
	// closing records that Close has started and direct writes must stop.
	closing bool
	// closed records that the close sequence finished.
	closed bool
	// directMu joins synchronous preparation and GC transactions before closing.
	directMu sync.RWMutex
	// directClosed records that Close joined direct transactions, guarded by
	// directMu.
	directClosed bool
	// fills groups concurrent cache fills into shared transactions.
	fills fillQueue
	// fronts holds the provers of the settle front, as ProveFront
	// describes.
	fronts frontProvers
	// recountOnRewrite makes every physical transaction's list rewrites and
	// released unparks owe a recount, as block_gc.Records.RecountOnRewrite
	// describes, the rollback switch the store config's
	// CollectorRecountOnRewrite sets.
	recountOnRewrite bool
	// peerHeldPending makes every put land an absent child its writer
	// declares held by peers (block.PutBatchEntry.PeerHeld) as pending, as
	// block_gc.PutHold.IgnorePeerHeld describes, the rollback switch the
	// store config's CollectorPeerHeldPending sets.
	peerHeldPending bool
	// adoptStrictListless makes the Volume's adoptions refuse every holder of a
	// block stored without a child list, as block_gc.AdoptStrictness
	// describes, the rollback switch the store config's AdoptStrictListless
	// sets.
	adoptStrictListless bool
	// listless makes every Land store bytes and move roots only, as
	// block_gc.LandListless describes, and every cache fill write no fill
	// roots, the store config's SkipChildLists. It is set only on a writable
	// Volume with atomic commits whose state records ListsDropped.
	listless bool
	// listsDropped reports that the Volume's state records ListsDropped, read
	// at open, or that this open recorded it: its child lists no longer tell
	// which blocks it stores.
	listsDropped bool
	// formatVersion is the store format version active on this Volume
	// (FormatVersion or FormatReadable). Stores at FormatReadable run the
	// format 13 held-edge paths.
	formatVersion uint64
	// sliceBudget is how long each adoption slice and list rebuild
	// transaction of the Volume may hold the writer, as
	// block_gc.UpkeepSlices describes: block_gc.DefaultSliceBudget, or zero,
	// bounding them by records alone, when the store config's
	// CollectorRecordSlices, the rollback switch, is set.
	sliceBudget time.Duration
	// fillHold is how long a fill's leased root holds the block it gives
	// birth to, the collector's grace period. Zero uses the default grace
	// period.
	fillHold time.Duration
	// closeErr stores the error from Close.
	closeErr error
	// rootPinMu guards reader pin counts and stages. Direct transactions take
	// it to carry released pins, so it is never held while opening a volume
	// transaction.
	rootPinMu csync.Mutex
	// rootPins counts the reader pins by root name.
	rootPins map[string]*rootPin
	// idlePins are the reader pins with no reader and no write in flight,
	// which the next changing direct transaction releases, by root name.
	idlePins map[string]*rootPin
	// stages are the open stages by name, and released stages whose roots no
	// commit has released yet.
	stages map[string]*openStage
	// releasedStages queues the released stages whose roots no commit has
	// released yet, oldest first, guarded by rootPinMu. A transaction takes a
	// stage off the queue while it releases a slice of the stage's roots and
	// returns it to the front unless it released the stage to its end.
	releasedStages []string
	// stageWake holds one pending request for the idle drain of the released
	// stages.
	stageWake chan struct{}
	// drainCancel stops the idle drain of released stages, nil without one.
	drainCancel context.CancelFunc
	// drainDone closes when the idle drain has stopped.
	drainDone chan struct{}
	// drainPass, when set before a stage is released, is called with the
	// result of each transaction of the idle drain, once its edits settled.
	// Tests use it to wait for a pass instead of polling.
	drainPass func(err error)
	// rootPinsClosed records that Close released the reader pins.
	rootPinsClosed bool
	// renewCancel stops the renewal of leased roots, nil without one.
	renewCancel context.CancelFunc
	// renewDone closes when the renewal has stopped.
	renewDone chan struct{}
	// lease records the leases this process holds its roots under.
	lease processLease
	// obsoleteCancel stops the obsolete records sweep, nil without one.
	obsoleteCancel context.CancelFunc
	// obsoleteDone closes when the obsolete records sweep has stopped.
	obsoleteDone chan struct{}
	// dropSweep deletes the child lists of a Volume that dropped them while
	// its owner keeps it on.
	dropSweep droppedListSweep
	// reclaim returns the store's free pages to the disk while its owner
	// keeps it on.
	reclaim freePageReclaim
	// heldCancel stops the format 13 background pending-recovery and owe pass.
	heldCancel context.CancelFunc
	// heldDone closes when the format 13 background upkeep has stopped.
	heldDone chan struct{}
	// releaseCancel stops the release of attested roots, nil without one.
	releaseCancel context.CancelFunc
	// releaseDone closes when the release of attested roots has stopped.
	releaseDone chan struct{}
	// adoptCancel stops the background adoption, nil without one.
	adoptCancel context.CancelFunc
	// adoptLogged is when the adoption in progress last logged, guarded by
	// adoptMu.
	adoptLogged time.Time
	// adoptDone closes when the background adoption has stopped.
	adoptDone chan struct{}
	// adoptWake holds one pending request for a background adoption pass,
	// nil without a background adoption.
	adoptWake chan struct{}
	// proofMu guards the pending root proofs and the free count. It is never
	// held across a volume transaction.
	proofMu sync.Mutex
	// rootProofs are the completion proofs no commit has carried yet, keyed by
	// block key.
	rootProofs map[string]*block.BlockRef
	// frees counts the collector transactions that may have freed blocks.
	frees uint64
	// removedWatch holds the watchers of committed removals.
	removedWatch removedWatchers
	// healthBcast guards health and wakes its watchers when it changes.
	healthBcast broadcast.Broadcast
	// health is the collection phase and the measured sizes of the volume.
	health healthState
	// healthSizes measures the storage's sizes, may be nil.
	healthSizes HealthSizesFn
	// healthWake asks the size measurement to run soon, after a collection
	// may have freed space.
	healthWake chan struct{}
	// healthCancel stops the size measurement, may be nil.
	healthCancel context.CancelFunc
	// healthDone closes when the size measurement has stopped.
	healthDone chan struct{}
	// reserved mirrors health.reserve for the new-data entry points, which
	// read it without healthBcast.
	reserved atomic.Bool
	// writtenBytes counts the new data the volume admitted or committed, for
	// the size measurement.
	writtenBytes atomic.Uint64
	// healthDueAt is the writtenBytes at which the next size measurement is
	// due, zero before the first.
	healthDueAt atomic.Uint64
	// puts counts the new blocks of each write path, for the flows.
	puts [numPutPaths]putCount
	// le logs the first caller of each write path putting a block without
	// its references, may be nil.
	le *logrus.Entry
	// storageFlows fills in the flows the storage counts, may be nil.
	storageFlows func(*volume.VolumeFlows)
	// heldMode is what Land does with a root move that requires its blocks
	// held when one is not, and with a put of a block nothing holds, from
	// Config.RootHeldCheck.
	heldMode block_gc.HeldMode
	// notHeld counts the blocks observed not held, by block_gc.NotHeldReason.
	notHeld [block_gc.NotHeldPut + 1]atomic.Uint64
	// upgraded is set when this open upgraded the store's data, from the
	// format version upgradedFrom.
	upgraded     bool
	upgradedFrom uint64
	// stageSlice bounds the entries one transaction of a staged batch lands,
	// as prepareStaged describes. Zero lands each batch in one transaction.
	stageSlice int
	// coalesceRenewals skips a writer's lease renewal that an earlier one
	// covered, as renewShort describes. coalesceRenewalsEnv set to "0"
	// clears it.
	coalesceRenewals bool
}

// KvtxVolume is an interface for a volume with a kvtx store.
type KvtxVolume interface {
	// Volume is extended by KvtxVolume.
	volume.Volume

	// GetKvtxStore returns the underlying kvtx store.
	GetKvtxStore() kvtx.Store
	// GetKvKey returns the instance of KvKey used to build keys.
	GetKvKey() *store_kvkey.KVKey
}

// NewVolume builds a new key-value volume with the default in-memory
// coordinator, no logger and no storage flows.
//
// store /may/ optionally also be a store_kvtx.Store. The Volume owns closeFn
// from the call on: Close calls it, and a NewVolume that fails, whether by an
// error or a panic, calls it before it returns, so the caller never does.
func NewVolume(
	ctx context.Context,
	storeID string,
	kvkey *store_kvkey.KVKey,
	store kvtx.Store,
	conf *store_kvtx.Config,
	noGenerateKey,
	noWriteKey bool,
	statsFn StatsFn,
	closeFn func() error,
	deleteFn ...func() error,
) (*Volume, error) {
	return NewVolumeWithBackend(nil, nil, nil, ctx, storeID, kvkey, store, conf, noGenerateKey, noWriteKey, statsFn, closeFn, deleteFn...)
}

// NewVolumeWithBackend builds a key-value volume bound to its backend: the
// coordinator coordinate wraps around the default one, the logger and the
// storage flows. It binds them before it starts any background work, since
// that work reads them. It takes ownership of closeFn under the same contract
// as NewVolume.
func NewVolumeWithBackend(
	coordinate func(string, coord.Coordinator) coord.Coordinator,
	logger *logrus.Entry,
	storageFlows func(*volume.VolumeFlows),
	ctx context.Context,
	storeID string,
	kvkey *store_kvkey.KVKey,
	store kvtx.Store,
	conf *store_kvtx.Config,
	noGenerateKey,
	noWriteKey bool,
	statsFn StatsFn,
	closeFn func() error,
	deleteFn ...func() error,
) (_ *Volume, err error) {
	// Own closeFn until the Volume is built.
	var op volume.Opening
	defer op.Settle(&err)
	if closeFn != nil {
		op.Hold(closeFn)
	}

	// Build the Volume around its key-value store and cleanup callbacks. A
	// BlockDomain serves the blocks outside a transaction.
	v := &Volume{
		Store:     store_kvtx.NewKVTx(kvkey, store, conf),
		kvtxStore: store,
		kvKey:     kvkey,
		statsFn:   statsFn,
		closeFn:   closeFn,
		health:    healthState{phase: volume.VolumeGCPhase_VOLUME_GC_PHASE_IDLE, phaseStart: time.Now()},

		recountOnRewrite:    conf.GetCollectorRecountOnRewrite(),
		peerHeldPending:     conf.GetCollectorPeerHeldPending(),
		adoptStrictListless: conf.GetAdoptStrictListless(),
	}
	if !conf.GetCollectorRecordSlices() {
		v.sliceBudget = block_gc.DefaultSliceBudget
	}
	if !conf.GetStageOneTransaction() {
		v.stageSlice = stageSliceEntries
	}
	v.reclaim.free.Store(-1)
	v.coalesceRenewals = os.Getenv(coalesceRenewalsEnv) != "0"
	if domain, ok := store.(BlockDomain); ok {
		v.Store = store_kvtx.NewKVTxWithBlockStore(kvkey, store, domain.GetBlockStore(), conf)
	}
	if len(deleteFn) != 0 {
		v.deleteFn = deleteFn[0]
	}
	if ro, ok := store.(kvtx.ReadOnlyStore); ok {
		v.readOnly = ro.ReadOnly()
	}

	// Load or claim the Volume identity and initialize its storage.
	v, err = initVolume(ctx, v, storeID, conf.GetCollectorFrees(), conf.GetRefuseFormatUpgrade(), noGenerateKey, noWriteKey)
	if err != nil {
		return nil, err
	}

	// Coordinate direct writers using the initialized Volume identity, and
	// bind the backend before any background work starts.
	v.volumeCoordinator = coord_inmem.ForVolume(v.GetID())
	if coordinate != nil {
		v.volumeCoordinator = coordinate(v.GetID(), v.volumeCoordinator)
	}
	v.le = logger
	v.storageFlows = storageFlows

	// Keep liveness, roots, pins and stages on a store that commits atomically.
	if atomicStore, ok := store.(kvtx.AtomicCommitStore); ok && atomicStore.SupportsAtomicCommit() {
		v.atomic = true
		if orderedStore, ok := store.(kvtx.OrderedCommitStore); ok {
			v.ordered = orderedStore
		}
		grace, err := parseGrace(conf.GetCollectorGraceDur())
		if err != nil {
			return nil, volume.Permanent(err)
		}
		// Refuse a mistyped upkeep hold switch here, before every upkeep
		// transaction fails on it (kvtx.BackgroundHoldEnv).
		if _, err := kvtx.BackgroundHold(); err != nil {
			return nil, volume.Permanent(err)
		}
		if b, ok := store.(kvtx.BoundReadsStore); ok {
			v.boundReads = b.SupportsBoundReads()
		}
		// Read liveness state first so offline maintenance opens with
		// PreserveCollectorFrees keep an existing frees=true switch intact and
		// enforce root holds without forcing a recount on the next start.
		state, parked, err := v.ReadLiveness(ctx)
		if err != nil {
			return nil, err
		}
		preserveFrees := conf.GetPreserveCollectorFrees()
		frees := conf.GetCollectorFrees() || (preserveFrees && state.GetFrees())
		v.heldMode = rootHeldMode(conf.GetRootHeldCheck(), frees)

		// Keep no child lists when the config skips them, on a Volume that
		// hides no block a listless Land could not reveal again. A Volume
		// that dropped its lists lands listless and never frees from then
		// on, with or without the switch: a Land that keeps lists would
		// refuse a root onto a block stored without one.
		v.listsDropped = state.GetListsDropped()
		skip := conf.GetSkipChildLists()
		if (skip || v.listsDropped) && !v.readOnly {
			if err := checkListless(conf, state, parked, frees && skip, v.heldFormat()); err != nil {
				return nil, volume.Permanent(err)
			}
			v.listless = true
			v.heldMode = block_gc.HeldOff
		}
		if frees && (v.listless || v.listsDropped) {
			frees = false
			if v.le != nil {
				v.le.Warn("collector frees disabled: the volume dropped its child lists")
			}
		}
		if frees && (!kvtx.SerializesWriters(store) || v.heldMode != block_gc.HeldEnforce) {
			frees = false
			if v.le != nil {
				v.le.Warn("collector frees disabled: store must serialize writers and enforce root holds")
			}
		}

		// Record the frees switch as configured, which turns frees on by
		// returning the Volume to unadopted for a recount (block_gc.SetFrees).
		if !v.readOnly {
			if conf.GetStampHeldFormat() && !v.heldFormat() {
				if _, err := v.stampHeldFormat(ctx, false); err != nil {
					return nil, err
				}
			}
			if err := v.advanceOpenEpoch(ctx); err != nil {
				return nil, err
			}
			if v.listless && !v.listsDropped {
				if _, err := block_gc.MarkListsDropped(ctx, collectorStore{v: v}); err != nil {
					return nil, err
				}
				v.listsDropped = true
			}
			if _, err := block_gc.SetFrees(ctx, collectorStore{v: v}, frees); err != nil {
				return nil, err
			}
			// Keep the log heads in the layout this process selects
			// (block_gc.LogHeadsEnv), and start from the state it leaves.
			split, err := block_gc.LogHeadsSplit()
			if err != nil {
				return nil, volume.Permanent(err)
			}
			state, err = block_gc.SetLogLayout(ctx, collectorStore{v: v}, split)
			if err != nil {
				return nil, err
			}
		}
		v.collector = v.newCollector(collectorStore{v: v}, frees, conf.GetCollectorKeepUnreferenced(), grace)
		v.fillHold = grace
		if err := v.startLiveness(ctx, state, parked, preserveFrees); err != nil {
			return nil, err
		}

		// Release the attested roots in the background while attested roots
		// are off.
		if !v.readOnly && !block.AttestedRootsOn() {
			releaseCtx, cancelRelease := context.WithCancel(context.WithoutCancel(ctx))
			v.releaseCancel, v.releaseDone = cancelRelease, make(chan struct{})
			go v.runAttestedRelease(releaseCtx)
		}
	}
	op.Handoff()
	return v, nil
}

// checkListless returns why a Volume with state, which parked a block when
// parked is set, may not skip its child lists under conf with frees as
// resolved, or nil. A listless Land counts no holder and clears no park or
// unmark, so the Volume must free nothing and hide nothing: frees off, no
// format 13 held edges, and a generation that is Settled or Open with no
// parked block.
func checkListless(conf *store_kvtx.Config, state *block_gc.LivenessState, parked, frees, heldFormat bool) error {
	switch {
	case frees:
		return errors.New("skip_child_lists requires collector frees off")
	case conf.GetStampHeldFormat() || heldFormat:
		return errors.New("skip_child_lists refuses a format 13 store and stamp_held_format")
	case state.GetGeneration() == block_gc.Generation_GENERATION_SWEEPING:
		return errors.New("skip_child_lists refuses a volume whose settle is sweeping")
	case state.GetGeneration() == block_gc.Generation_GENERATION_OPEN && parked:
		return errors.New("skip_child_lists refuses a volume that parked a block")
	case !state.GetListsDropped() && (state.GetAdoption() == block_gc.Adoption_ADOPTION_ADOPTING || len(state.GetRelease().GetBlock()) != 0):
		// The drop ends the run without deleting its records, and no later
		// adoption could clean them up.
		return errors.New("skip_child_lists refuses a volume with an adoption or release in progress")
	}
	return nil
}

// rootHeldMode returns the Land mode for check: off and observe as set, and
// otherwise refusal exactly while the collector frees, observation while it
// does not.
func rootHeldMode(check store_kvtx.RootHeldCheck, frees bool) block_gc.HeldMode {
	switch {
	case check == store_kvtx.RootHeldCheck_ROOT_HELD_CHECK_OFF:
		return block_gc.HeldOff
	case check == store_kvtx.RootHeldCheck_ROOT_HELD_CHECK_OBSERVE || !frees:
		return block_gc.HeldObserve
	}
	return block_gc.HeldEnforce
}

// WritersWaiting reports whether a foreground write transaction waits for the
// volume's backing store writer.
func (v *Volume) WritersWaiting() bool {
	if w, ok := v.kvtxStore.(kvtx.WriterQueueStore); ok {
		return w.WritersWaiting()
	}
	return false
}

// newCollector returns the collector of the Volume over store, which frees
// when frees is set and runs no reference scan when keepUnreferenced is,
// with grace as its grace period, zero for the default grace period.
func (v *Volume) newCollector(store block_gc.Store, frees, keepUnreferenced bool, grace time.Duration) *block_gc.Collector {
	opts := block_gc.CollectorOptions{
		Frees:            frees,
		Grace:            grace,
		Now:              v.now,
		Phase:            v.collectorPhase,
		KeepUnreferenced: keepUnreferenced,
	}
	if w, ok := v.kvtxStore.(kvtx.WriterQueueStore); ok {
		opts.WritersWaiting = w.WritersWaiting
	}
	return block_gc.NewCollector(store, opts)
}

// parseGrace parses the collector's grace period, zero for the default grace
// period. It refuses a grace no longer than the lease of a leased root,
// rootLease, as the Config field says, outside a test binary, where a test
// sets a shorter one to collect at once.
func parseGrace(dur string) (time.Duration, error) {
	// An empty setting uses the default grace period.
	if dur == "" {
		return 0, nil
	}

	// Parse a positive duration.
	grace, err := time.ParseDuration(dur)
	if err != nil {
		return 0, errors.Join(errors.New("parse collector_grace_dur"), err)
	}
	if grace <= 0 {
		return 0, errors.New("collector_grace_dur must be positive")
	}

	// Require a grace past the root lease outside tests.
	if grace <= rootLease && !testing.Testing() {
		return 0, errors.New("collector_grace_dur " + grace.String() + " must exceed the root lease of " + rootLease.String())
	}
	return grace, nil
}

// ReadLiveness reads the Volume's liveness state and, for a Volume whose
// generation is Open, whether it parked any block, in one read snapshot. It
// writes nothing, so it serves a read-only Volume.
func (v *Volume) ReadLiveness(ctx context.Context) (*block_gc.LivenessState, bool, error) {
	var state *block_gc.LivenessState
	var parked bool
	err := v.readRecords(ctx, func(rec *block_gc.Records) error {
		// Read the state, then whether an Open Volume parked any block.
		var err error
		state, err = rec.GetState(ctx)
		if err != nil || state.GetGeneration() != block_gc.Generation_GENERATION_OPEN {
			return err
		}
		parked, err = rec.AnyParked(ctx)
		return err
	})
	return state, parked, err
}

// startLiveness starts the renewal of this process's leased roots from state,
// the liveness state ReadLiveness read, starts or resets an adoption left
// in progress and, when a format upgrade left records of obsolete kinds,
// starts their background sweep. parked reports whether an Open
// Volume parked any block. A read-only Volume only reads the liveness state.
func (v *Volume) startLiveness(ctx context.Context, state *block_gc.LivenessState, parked, preserveFrees bool) error {
	// Record whether the Volume settled and hides no block.
	if state.GetGeneration() == block_gc.Generation_GENERATION_SETTLED {
		v.settled.set(v.settled.load())
	}
	v.hidesNone.Store(!v.readOnly && !v.collector.Frees() &&
		state.GetGeneration() == block_gc.Generation_GENERATION_OPEN && !parked)

	// A read-only Volume reads its liveness state as it stands and starts
	// no background writer.
	if v.readOnly {
		return nil
	}

	// Offline maintenance opens with PreserveCollectorFrees leave any adoption
	// state untouched and do not launch a background adoption goroutine.
	if !preserveFrees {
		// Reset an adoption left in progress when the collector does not free:
		// no background adoption runs to take it over, and the switch that turns
		// frees on returns the Volume to unadopted anyway, while each Land would
		// keep logging and marking for it. With frees on, the background adoption
		// below takes the run over at its cursor.
		if state.GetAdoption() == block_gc.Adoption_ADOPTION_ADOPTING && !v.collector.Frees() {
			if err := block_gc.ResetAdoption(ctx, collectorStore{v: v}); err != nil {
				return err
			}
		}

		// Adopt an unadopted Volume in the background when its collector frees,
		// as CollectorFrees describes: frees need exact counts, and without them
		// nothing reads the counts. An adoption a closed or crashed process left
		// in progress continues at its cursor. Child lists an older format left
		// unverified adopt as they are, and the old generation's settle verifies
		// them before any free. The adoption also runs again whenever a list
		// rebuild returns the Volume to unadopted. An adopted Volume never
		// adopts again here.
		if v.collector.Frees() {
			adoptCtx, cancelAdopt := context.WithCancel(context.WithoutCancel(ctx))
			v.adoptCancel, v.adoptDone = cancelAdopt, make(chan struct{})
			v.adoptWake = make(chan struct{}, 1)
			if state.GetAdoption() != block_gc.Adoption_ADOPTION_ADOPTED {
				v.wakeAdopt()
			}
			go v.runBackgroundAdopt(adoptCtx)
		}
	}

	// Sweep the records of the kinds an upgrade left obsolete.
	if kinds := state.GetObsoleteKinds(); len(kinds) != 0 {
		sweepCtx, cancelSweep := context.WithCancel(context.WithoutCancel(ctx))
		v.obsoleteCancel, v.obsoleteDone = cancelSweep, make(chan struct{})
		go v.runObsoleteSweep(sweepCtx, bytes.Clone(kinds))
	}

	// Run format 13 pending recovery and the background owe pass on stamped stores.
	if !v.readOnly && v.heldFormat() {
		heldCtx, cancelHeld := context.WithCancel(context.WithoutCancel(ctx))
		v.heldCancel, v.heldDone = cancelHeld, make(chan struct{})
		go v.runHeldUpkeep(heldCtx)
	}

	// Renew the leased roots this process will hold, last, so a failed open
	// leaves no renewal running.
	renewCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	v.renewCancel, v.renewDone = cancel, make(chan struct{})
	go v.runRootRenewal(renewCtx)

	// Drain the released stages while no writer carries them.
	drainCtx, cancelDrain := context.WithCancel(context.WithoutCancel(ctx))
	v.drainCancel, v.drainDone = cancelDrain, make(chan struct{})
	go v.runStageDrain(drainCtx)
	return nil
}

// FormatUpgrade returns the format version the open upgraded the store's data
// from, and whether it upgraded any: false for an empty store, a store at the
// current version, and a read-only open.
func (v *Volume) FormatUpgrade() (from uint64, upgraded bool) {
	return v.upgradedFrom, v.upgraded
}

// heldFormat reports whether the Volume is stamped at format 13 or newer.
func (v *Volume) heldFormat() bool {
	return v.formatVersion >= store_kvkey.FormatHeld
}

// initVolume brings the store to the current format and loads or claims the
// Volume identity. An empty store is born with the frees switch as frees
// sets it. A writable Volume refuses a store with data at an older format,
// as upgradeFormat describes, when refuseUpgrade is set. A read-only Volume
// refuses a store that needs an upgrade with volume.ErrReadOnlyUpgrade and
// never writes a generated identity.
func initVolume(
	ctx context.Context,
	v *Volume,
	storeID string,
	frees,
	refuseUpgrade,
	noGenerateKey,
	noWriteKey bool,
) (*Volume, error) {
	// Require a read-only store at a readable format, and keep a generated
	// identity out of it.
	if v.readOnly {
		version, err := readFormatVersion(ctx, v.kvtxStore, v.kvKey)
		if err != nil {
			return nil, err
		}
		if version < store_kvkey.FormatVersion || version > store_kvkey.FormatReadable {
			return nil, volume.Permanent(errors.Join(volume.ErrReadOnlyUpgrade, errors.New("store format version "+strconv.FormatUint(version, 10))))
		}
		v.formatVersion = version
		noWriteKey = true
	}

	// Bring a writable store to the current format before any read.
	if !v.readOnly {
		from, upgraded, err := upgradeFormat(ctx, v.kvtxStore, v.kvKey, frees, refuseUpgrade)
		if err != nil {
			return nil, err
		}
		v.upgraded, v.upgradedFrom = upgraded, from
		if upgraded || from == 0 {
			v.formatVersion = store_kvkey.FormatVersion
		} else {
			v.formatVersion = from
		}
	}

	// Load the stored identity.
	peerPriv, err := v.LoadPeerPriv(ctx)
	if err != nil {
		return nil, err
	}

	// Generate an identity when none is stored, and store it unless another
	// mount of the same store committed one first.
	if peerPriv == nil {
		if noGenerateKey {
			return nil, volume.Permanent(volume.ErrPeerKeyMissing)
		}
		peerPriv, _, err = crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			return nil, err
		}
		if !noWriteKey {
			peerPriv, err = v.claimPeerPriv(ctx, peerPriv)
			if err != nil {
				return nil, err
			}
		}
	}

	// Build the peer and derive the volume id from its peer id.
	v.Peer, err = peer.NewPeer(peerPriv)
	if err != nil {
		return nil, err
	}
	v.volumeID = volume.NewVolumeID(storeID, v.Peer.GetPeerID())

	// Assign an ID to this process's pins and stages.
	v.procID = ulid.NewULID()
	v.rootPins = make(map[string]*rootPin)
	v.idlePins = make(map[string]*rootPin)
	v.stages = make(map[string]*openStage)
	v.stageWake = make(chan struct{}, 1)
	return v, nil
}

// claimPeerPriv stores priv as the volume identity unless one is already
// stored, and returns the stored identity. The check and the write share one
// write transaction, so concurrent mounts of one store agree on the identity
// even when their earlier reads saw an older revision.
func (v *Volume) claimPeerPriv(ctx context.Context, priv crypto.PrivKey) (crypto.PrivKey, error) {
	// Read the identity under the writer.
	tx, err := v.kvtxStore.NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	key := v.kvKey.GetPeerPrivKey()
	data, found, err := tx.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	if found && len(data) != 0 {
		return keypem.ParsePrivKeyPem(data)
	}

	// Store the new identity.
	data, err = keypem.MarshalPrivKeyPem(priv)
	if err != nil {
		return nil, err
	}
	if err := tx.Set(ctx, key, data); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return priv, nil
}

// GetID returns the computed volume id.
func (v *Volume) GetID() string {
	return v.volumeID
}

// GetPeerID returns the volume peer ID.
func (v *Volume) GetPeerID() peer.ID {
	return v.Peer.GetPeerID()
}

// GetPeer returns the Peer object.
// If withPriv=false ensure that the Peer returned does not have the private key.
func (v *Volume) GetPeer(ctx context.Context, withPriv bool) (peer.Peer, error) {
	vp := v.Peer
	if !withPriv {
		return peer.NewPeerWithPubKey(vp.GetPubKey())
	}
	return vp, nil
}

// GetKvtxStore returns the underlying kvtx store.
func (v *Volume) GetKvtxStore() kvtx.Store {
	return v.kvtxStore
}

// GetKvKey returns the instance of KvKey used to build keys.
func (v *Volume) GetKvKey() *store_kvkey.KVKey {
	return v.kvKey
}

// ScanObjectStoreKeys visits the keys beneath storeID in one read snapshot.
// Keys exclude the physical object-store prefix and are borrowed until fn returns.
func (v *Volume) ScanObjectStoreKeys(ctx context.Context, storeID string, fn func(key []byte) error) error {
	// Keep the namespace and its transaction together for the whole scan.
	tx, err := v.kvtxStore.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	prefix := v.kvKey.GetObjectStorePrefixByID(storeID)

	// Present logical keys without exposing the Volume's physical layout.
	return tx.ScanPrefixKeys(ctx, prefix, func(key []byte) error {
		return fn(key[len(prefix):])
	})
}

// ScanChildListCoverage visits every stored block and whether it has a child
// list, in one read snapshot. For an unlisted block it also reads its size.
// Listed blocks report zero bytes without reading their values. The caller must
// not open another transaction on this Volume from fn.
func (v *Volume) ScanChildListCoverage(ctx context.Context, fn func(ref *block.BlockRef, listed bool, unlistedBytes uint64) error) error {
	// Keep blocks and their child lists in the same physical snapshot.
	tx, err := v.kvtxStore.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	rec := OpenRecords(tx)
	prefix := v.kvKey.GetBlockFullPrefix()
	it := tx.Iterate(ctx, prefix, true, false)
	defer it.Close()

	// Decode each block key and read only an unlisted block's value.
	for it.Next() {
		// Resolve the block's child-list coverage in this snapshot.
		ref := &block.BlockRef{}
		if err := ref.UnmarshalVT(bytes.Clone(it.Key()[len(prefix):])); err != nil {
			return pkg_errors.Wrap(err, "decode stored block key")
		}
		listed, err := rec.HasChildren(ctx, ref)
		if err != nil {
			return err
		}

		// Measure unlisted storage without loading values of listed blocks.
		var size uint64
		if !listed {
			value, err := it.Value()
			if err != nil {
				return err
			}
			size = uint64(len(value))
		}

		// Hand over one record and stop promptly on the consumer's error.
		if err := fn(ref, listed, size); err != nil {
			return err
		}
	}
	return it.Err()
}

// GetStorageStats returns storage usage statistics for the volume.
func (v *Volume) GetStorageStats(ctx context.Context) (*volume.StorageStats, error) {
	if v.statsFn != nil {
		return v.statsFn(ctx)
	}
	return &volume.StorageStats{}, nil
}

// GetStorageStatsSnapshotWithWait returns storage usage statistics and a wait
// channel that closes when storage stats may have changed.
func (v *Volume) GetStorageStatsSnapshotWithWait(
	ctx context.Context,
) (*volume.StorageStats, <-chan struct{}, error) {
	// Subscribe to Volume statistics changes before reading the snapshot.
	var waitCh <-chan struct{}
	v.statsBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		waitCh = getWaitCh()
	})

	// Read the Volume statistics paired with the change notification.
	stats, err := v.GetStorageStats(ctx)
	if err != nil {
		return nil, nil, err
	}
	return stats, waitCh, nil
}

// reader reads the embedded store, marking durable reads.
func (v *Volume) reader() storeReader {
	return storeReader{StoreOps: v.Store, volume: v}
}

// broadcastStorageStatsChanged wakes watchers of the Volume storage statistics.
func (v *Volume) broadcastStorageStatsChanged() {
	v.statsBcast.HoldLock(func(broadcastFn func(), _ func() <-chan struct{}) {
		broadcastFn()
	})
}

// PutBlockBatch stores the entries in one transaction with their child lists,
// as block_gc.Land describes. A batch whose context carries a
// kvtx.BlockMarkRequest is stored with its markers in the same transaction. It
// returns volume.ErrReserve while the volume is in the reserve state, and
// block.ErrRefsUnknown for a block written without its child list.
func (v *Volume) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	// Store a batch that asked for marking with its markers in one transaction.
	if kvtx.GetBlockMarkRequest(ctx) != nil {
		return v.PrepareOwnedBlockBatch(ctx, "", entries)
	}

	// Refuse new data below the disk reserve. A batch of tombstones only
	// frees space, so it runs below the reserve too.
	if !onlyTombstones(entries) {
		if err := v.checkReserve(ctx, v.gateBytes(batchBytes(entries))); err != nil {
			return nil, err
		}
	}
	v.noteUnknownRefsBatch(putDirect, entries)

	// Store the batch with its liveness, where Land decides what a block
	// without its child list does, or as bytes alone on a store that keeps
	// none, which refuses one.
	var existed []bool
	var err error
	if v.HoldsRoots() {
		existed, err = v.putEntries(ctx, v.withDirectPlain, entries)
	} else if err = requireRefsKnown(entries); err == nil {
		existed, err = v.reader().PutBlockBatch(ctx, entries)
	}
	if err != nil {
		v.countRefused(putDirect, err)
		return nil, err
	}
	v.countPutBatch(putDirect, entries, existed)
	if len(entries) != 0 {
		v.broadcastStorageStatsChanged()
	}
	return existed, nil
}

// PutBlock stores the block as PutBlockBatch does. It returns
// volume.ErrReserve while the volume is in the reserve state, and
// block.ErrRefsUnknown for a block written without its child list.
func (v *Volume) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	// Store a block that asked for marking with its marker in one transaction.
	ctx = block.WithPutOpts(ctx, opts)
	putOpts, syncRequested := block.PutOptsWithoutSync(opts)
	if kvtx.GetBlockMarkRequest(ctx) != nil {
		ref, existed, err := v.PrepareOwnedBlock(ctx, "", data, putOpts)
		if err == nil && syncRequested {
			_, err = v.Sync(ctx)
		}
		return ref, existed, err
	}

	// Refuse new data below the disk reserve.
	if err := v.checkReserve(ctx, v.gateBytes(len(data))); err != nil {
		return nil, false, err
	}
	v.noteUnknownRefs(putDirect, data, putOpts)

	// Store the block with its liveness, where Land decides what a block
	// without its child list does, or as bytes alone on a store that keeps
	// none, which refuses one.
	var ref *block.BlockRef
	var exists bool
	if v.HoldsRoots() {
		entry, err := putEntry(data, putOpts, v.GetHashType())
		if err != nil {
			return nil, false, err
		}
		existed, err := v.putEntries(ctx, v.withDirectPlain, []*block.PutBatchEntry{entry})
		if err != nil {
			v.countRefused(putDirect, err)
			return nil, false, err
		}
		ref, exists = entry.Ref, existed[0]
	} else {
		if err := requireRefKnown(data, putOpts); err != nil {
			v.countRefused(putDirect, err)
			return nil, false, err
		}
		var err error
		ref, exists, err = v.Store.PutBlock(ctx, data, putOpts)
		if err != nil {
			return nil, exists, err
		}
	}

	// Count the block, and wake Volume statistics watchers when it adds
	// stored data.
	if ref != nil {
		v.countPut(putDirect, len(data), exists)
		if !exists {
			v.broadcastStorageStatsChanged()
		}
	}

	// Make the Volume durable when the block write requests synchronization.
	if syncRequested {
		if _, err := v.Sync(ctx); err != nil {
			return ref, exists, err
		}
	}
	return ref, exists, nil
}

// BeginReadOperation opens a read scope on the embedded store.
func (v *Volume) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	return v.reader().BeginReadOperation(ctx)
}

// SupportsConcurrentSnapshots reports whether a read scope opened on v may
// stay pinned alongside concurrent reads and writes without deadlock.
func (v *Volume) SupportsConcurrentSnapshots() bool {
	return v != nil && v.atomic && kvtx.SupportsConcurrentSnapshots(v.kvtxStore)
}

// GetBlock reads a block from the embedded store.
func (v *Volume) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	return v.reader().GetBlock(ctx, ref)
}

// GetBlockExists reports whether the embedded store holds ref, answering
// false for a block a put must store again, as hideAbsent describes.
func (v *Volume) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	return v.reader().GetBlockExists(ctx, ref)
}

// GetBlockExistsBatch reports whether the embedded store holds each of refs,
// answering false for each block a put must store again, as hideAbsent
// describes.
func (v *Volume) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return v.reader().GetBlockExistsBatch(ctx, refs)
}

// HasBlockBytes reports whether ref has bytes in the embedded store.
// Offline repair can use it to see parked bytes. Serving reads use
// GetBlockExists, which hides blocks the collector marks absent.
func (v *Volume) HasBlockBytes(ctx context.Context, ref *block.BlockRef) (bool, error) {
	return v.Store.GetBlockExists(ctx, ref)
}

// HasBlockBytesBatch is HasBlockBytes for a batch of refs.
func (v *Volume) HasBlockBytesBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return v.Store.GetBlockExistsBatch(ctx, refs)
}

// GetStoredBlock reads a block with its refs from the embedded store.
func (v *Volume) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return v.reader().GetStoredBlock(ctx, ref)
}

// GetStoredBlockBatch reads the blocks through the volume's reader.
func (v *Volume) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	return v.reader().GetStoredBlockBatch(ctx, refs, fn)
}

// RmBlock evicts a block's bytes and its proof, and reports the removal to the
// decoded-block cache. On a Volume that keeps liveness it keeps the block's
// child list and count, so evicting a live block leaves a hole the collector
// steps over and only the collector frees. Evict only bytes the store can
// fetch again, such as a writeback cache's blocks its remote holds: the
// proofs of the roots above the block stand.
func (v *Volume) RmBlock(ctx context.Context, ref *block.BlockRef) error {
	// Evict through a tombstone, or remove from a store without liveness.
	var err error
	if v.HoldsRoots() {
		_, err = v.putEntries(ctx, v.withDirectPlain, []*block.PutBatchEntry{{Ref: ref, Tombstone: true}})
	} else {
		err = v.reader().RmBlock(ctx, ref)
	}
	if err != nil {
		return err
	}
	v.broadcastStorageStatsChanged()
	return nil
}

// Sync forwards the durability barrier to the embedded store.
func (v *Volume) Sync(ctx context.Context) (bool, error) {
	// Synchronize block bytes through the embedded Volume store.
	fenced, err := v.Store.Sync(ctx)
	if err != nil {
		return false, err
	}

	// Flush ordered direct commits before waking statistics watchers.
	if v.ordered != nil {
		if err := v.ordered.Sync(ctx); err != nil {
			return false, err
		}
	}
	v.broadcastStorageStatsChanged()
	return fenced, nil
}

// OrdersWrites reports whether direct atomic writes commit with write
// ordering. Block and object store writes share one store, whose next full
// Commit makes every earlier ordered commit durable.
func (v *Volume) OrdersWrites() bool {
	return v.ordered != nil
}

// WaitDurable waits until every ordered commit completed before the call is
// durable, without forcing a flush.
func (v *Volume) WaitDurable(ctx context.Context) error {
	if v.ordered == nil {
		return nil
	}
	return v.ordered.WaitDurable(ctx)
}

// Maintenance lets a BlockDomain reclaim the space of removed blocks. Any
// other store reclaims it as it deletes their records.
func (v *Volume) Maintenance(ctx context.Context) error {
	// Report the maintenance, then measure the space it reclaimed.
	defer v.enterGCPhase(volume.VolumeGCPhase_VOLUME_GC_PHASE_MAINTENANCE)()
	defer v.wakeHealthSizes()
	if domain, ok := v.kvtxStore.(BlockDomain); ok {
		return domain.Maintenance(ctx)
	}
	return nil
}

// Close closes the volume, returning any errors.
// Close is idempotent: subsequent calls return the same error.
func (v *Volume) Close() error {
	// Claim the Volume close sequence or observe the existing closer.
	var waitCh <-chan struct{}
	started := false
	v.closeBcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		// Leave an already closed Volume unchanged.
		if v.closed {
			return
		}

		// Subscribe to completion when another caller is closing the Volume.
		if v.closing {
			waitCh = getWaitCh()
			return
		}

		// Stop new Volume writes and claim responsibility for cleanup.
		v.closing = true
		started = true
		broadcast()
	})

	// Join the existing Volume close sequence when another caller claimed it.
	if !started {
		if waitCh != nil {
			<-waitCh
		}
		return v.closeErr
	}

	// Stop the background liveness workers before closing storage.
	if v.heldCancel != nil {
		v.heldCancel()
		<-v.heldDone
	}
	if v.obsoleteCancel != nil {
		v.obsoleteCancel()
		<-v.obsoleteDone
	}
	v.closeDroppedListSweep()
	v.closeFreePageReclaim()
	if v.releaseCancel != nil {
		v.releaseCancel()
		<-v.releaseDone
	}
	if v.adoptCancel != nil {
		v.adoptCancel()
		<-v.adoptDone
	}
	if v.renewCancel != nil {
		v.renewCancel()
		<-v.renewDone
	}
	if v.drainCancel != nil {
		v.drainCancel()
		<-v.drainDone
	}

	// Release root pins and join direct Volume transactions.
	closeErr := v.closeRootPins()
	v.directMu.Lock()
	v.directClosed = true
	v.directMu.Unlock()

	// Stop measuring sizes, then close the reference graph and backing store.
	if v.healthCancel != nil {
		v.healthCancel()
		<-v.healthDone
	}
	if v.closeFn != nil {
		closeErr = errors.Join(closeErr, v.closeFn())
	}

	// Publish the Volume close result to all waiting callers.
	v.closeBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		v.closeErr = closeErr
		v.closed = true
		broadcast()
	})
	return v.closeErr
}

// Delete closes the volume and removes the backing store, then reports the
// removal of every block to the decoded-block cache.
func (v *Volume) Delete() error {
	if err := v.Close(); err != nil {
		return err
	}
	if v.deleteFn != nil {
		defer block.InvalidateAllRemovedBlocks()
		if err := v.deleteFn(); err != nil {
			return err
		}
	}
	v.broadcastStorageStatsChanged()
	return nil
}

// CaptureDurability returns the backing store's fixed ordered commit prefix.
func (v *Volume) CaptureDurability() kvtx.DurabilityPosition {
	if v.ordered == nil {
		return kvtx.DurabilityPosition{}
	}
	return v.ordered.CaptureDurability()
}

// _ is a type assertion
var (
	_ volume.Volume = (*Volume)(nil)
	_ KvtxVolume    = (*Volume)(nil)
)
