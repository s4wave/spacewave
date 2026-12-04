package space_world

import (
	"bytes"
	"context"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space/world/cursorcodec"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// DeferredRootMoveEnv selects, when set to "on" at open, admission root moves
// that land in the admission's durable step instead of the committer's turn.
const DeferredRootMoveEnv = "SPACEWAVE_WORLD_DEFERRED_ROOT_MOVE"

// Adapter implements the Space's replay body and World authority.
//
// Writes pipeline from admitted candidates; replay decides their outcomes.
// The operation log and checkpoint provide durability while intermediate pages
// stay buffered. Payload holds let successors replay after their author leaves.
//
// Invariants:
//   - The adopted checkpoint is always held by replay-base or checkpoint.
//   - A saved cursor's World is held by replay-cursor before its record moves.
//   - Each candidate starts from the last pending candidate or installed head.
//   - An installed head keeps every previously applied operation until replay
//     places or refuses it again.
//   - A head stays live from its install until its report and every accepted
//     admission that names it end (gatherLive), since the engine publishes it
//     after the Space moved on.
//   - Root moves hold all gatherLive Worlds before releasing old holders.
type Adapter struct {
	// le is the logger.
	le *logrus.Entry
	// opened gates body calls until Execute claims the Space and loads its roots.
	opened chan struct{}
	// so is the Space's SharedObject.
	so sobject.SharedObject
	// opts are the adapter's options.
	opts AdapterOptions
	// lookupOp resolves World operations: the built-in types, then the bus.
	lookupOp world.LookupOp
	// payloadVersionsMtx guards the driver and admission version cache.
	payloadVersionsMtx sync.Mutex
	// payloadVersions caches OpTypes.payloadVersion by operation type.
	payloadVersions map[string]uint32
	// bucketID is the SharedObject block store's bucket.
	bucketID string
	// cursors builds cursors with the shared World decode cache.
	cursors cursorcodec.Factory
	// pages buffers World pages for both the serving and replay engines.
	pages *block.PendingStore
	// queue queues admitted operations, in admission order.
	queue *opQueue
	// backfill keeps a local copy of the World while this device chose it.
	backfill *spaceBackfill
	// replay holds positions above the checkpoint, owned by the driver goroutine.
	replay *spaceReplay
	// missing blocks head publication until replay replaces reordered operations.
	// The driver goroutine owns it.
	missing map[string]struct{}
	// turnMtx serializes proposals from Begin to Release.
	turnMtx csync.Mutex
	// rootLedger owns every block-ref hold, root-move queue, background store
	// token, and trim serialization.
	rootLedger
	// stateHold tracks the last order Hold saw, owned by the driver goroutine.
	stateHold *payloadState
	// resetPlanned lets tests park a payload reset before it takes rootMtx.
	resetPlanned func()
	// bcast guards fields below unless another owner is stated.
	bcast broadcast.Broadcast
	// head is the installed head.
	head world.Head
	// headState is the World state of head.
	headState *InnerState
	// writer is the last pending candidate head, or head.
	writer world.Head
	// pending holds undecided admissions in admission order.
	pending []*spaceAdmission
	// fences maps applied fence hashes to answers.
	fences map[string]*spaceFence
	// expectWrites enables ExpectedWrite when signer receipts are available.
	expectWrites bool
	// orderedHolds selects write ordering for holdAdmitted when the store supports it.
	orderedHolds bool
	// deferMoves queues the admission root moves for the durable step; see
	// DeferredRootMoveEnv.
	deferMoves bool
	// cover records installed checkpoint coverage, nil before the first install.
	cover *checkpointCover
	// reportable is the installed head whose retained roots are held, which
	// the head watches report. Its seqno only grows, except when Install
	// adopts a checkpoint whose World disagrees with the replay suffix it
	// replaces, which can lower the head's seqno.
	reportable world.Head
	// turnBase is the base of the open writer turn, held live from Begin
	// until the turn's Release, or the zero Head.
	turnBase world.Head
	// watches are the WatchHead registrations.
	watches []*headWatch
	// accepted holds each accepted admission from its decision until its
	// Release, so the head it names stays live while its committer publishes
	// it. An admission whose committer abandoned the wait is not held.
	accepted map[*spaceAdmission]struct{}
	// installed records whether the first checkpoint was installed.
	installed bool
	// checkpoint and checkpointSeqno are the checkpoint backfill copies.
	checkpoint      *InnerState
	checkpointSeqno uint64
	// headHeight and headPositions locate head in checkpoint and replay order.
	headHeight    uint64
	headPositions int
	// acceptHeight records the last fully published checkpoint height.
	// Covered admissions wait until its retained roots are held.
	acceptHeight uint64
	// replayState drives gateWrite, starting in Opening.
	replayState *sobject.SOReplayState
	// handlerWait belongs to the body driver and waits for a replay handler.
	handlerWait *handlerWait
	// engine serves from publication until retirement.
	engine *Engine
	// worldGen counts World replacements: published heads that replaced the
	// World below the last published head. installHead counts one in the
	// critical section that publishes the head, so serve reads a head and the
	// count of the World it belongs to together. engineGen is the count
	// engine was built at. The serving loop replaces an engine whose count is
	// behind.
	worldGen, engineGen uint64
	// replacing records a checkpoint install that left the replay head below
	// the published head, until installHead publishes the replay head and
	// counts the replacement. It covers a head that replay raises again
	// before installHead runs, such as while an operation is missing.
	replacing bool
	// reloading fences later writes until retirement after an unknown outcome.
	reloading bool
	// settles tracks this device's unknown writes across adapters.
	settles *settleSet
	// settleSeq bounds which earlier writes the opening order can settle.
	// It is fixed before opened closes.
	settleSeq uint64
	// runCtx ends every background store when Execute's run ends.
	runCtx context.Context
	// cursorSaving reports that a cursor save runs in the background.
	cursorSaving atomic.Bool
	// readers keeps engine snapshots live through retirement until engine close.
	readers worldReaders
	// holders counts the AcquireEngine holds on engine.
	holders int
	// ownership caches ownershipHead, guarded by bcast.
	ownership     *sobject.SOOwnership
	ownershipHead []byte
}

// NewAdapter returns the adapter of the Space World of so. Execute serves it.
func NewAdapter(le *logrus.Entry, so sobject.SharedObject, opts AdapterOptions) (*Adapter, error) {
	// Require a transform factory.
	if opts.StepFactorySet == nil {
		return nil, errors.New("space world adapter requires a step factory set")
	}
	if opts.MaxPendingBytes == 0 && !opts.transient {
		opts.MaxPendingBytes = defaultMaxPendingBytes
	}
	settles := opts.settles
	if settles == nil {
		settles = newSettleSet()
	}

	// Share page buffering and decoding between serving and replay.
	store := so.GetBlockStore()
	orderedHolds := sobject.OrdersBlockWrites(so) || forceOrderedHolds.Load()
	a := &Adapter{
		le:           le,
		opened:       make(chan struct{}),
		so:           so,
		opts:         opts,
		bucketID:     store.GetID(),
		cursors:      cursorcodec.New(le, opts.Bus, opts.StepFactorySet, store.GetDecodedBlockCache(), !opts.transient),
		pages:        block.NewPendingStore(store, opts.MaxPendingBytes),
		queue:        &opQueue{so: so},
		missing:      make(map[string]struct{}),
		expectWrites: os.Getenv(ExpectWriteEnv) != "off",
		orderedHolds: orderedHolds,
		rootLedger: rootLedger{
			moves:            newRootMoveQueue(orderedHolds),
			held:             make(map[string]*block.BlockRef),
			cursorWorlds:     rootSet{name: RootReplayCursor},
			pendingWorlds:    rootSet{name: RootPending},
			checkpointWorlds: rootSet{name: RootCheckpoint},
			imported:         rootSet{name: RootImport},
			payloads:         rootSet{name: RootReplayPayloads},
			retained:         newRetainedHold(),
		},
		deferMoves:      !opts.transient && (os.Getenv(DeferredRootMoveEnv) == "on" || forceDeferredMoves.Load()),
		fences:          make(map[string]*spaceFence),
		payloadVersions: make(map[string]uint32),
		replayState:     newReplayOpening(),

		settles: settles,
	}
	a.pages.SetKeepStaged(keepStaged)
	a.lookupOp = a.buildLookupOp()
	a.replay = &spaceReplay{a: a}
	a.backfill = newSpaceBackfill(a)

	// Let transient replay run immediately under its caller-owned stage epoch.
	if opts.transient {
		a.replay.stage = newReplayStage(a.pages)
		close(a.opened)
	}
	return a, nil
}

// Execute claims the Space, opens its held state, and serves its World until
// ctx ends. It drains body calls and background stores before releasing the claim.
func (a *Adapter) Execute(ctx context.Context) error {
	// Claim the Space after the previous body drains; detach runs last.
	stopBody, detach, err := a.so.SetBody(ctx, a)
	if err != nil {
		return err
	}
	defer detach()
	runCtx, stopRun := context.WithCancel(ctx)
	a.runCtx = runCtx

	// Drain startup and serving work before releasing replay resources.
	defer func() {
		// Join every driver and voter call while retaining the body's claim.
		stopBody()

		// Refuse new stores, cancel the running stores and drain their holds.
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			a.stopped = true
		})
		stopRun()
		a.landShutdown(ctx)
		a.waitBackground()

		// End replay only after its last user has returned.
		a.replay.close()
		a.replay.stage.end()
	}()

	// Read what an earlier run held, then let the driver step the body.
	if err := a.loadRoots(ctx); err != nil {
		return err
	}
	if err := a.loadCursor(ctx); err != nil {
		a.le.WithError(err).Warn("saved replay cursor is not readable, replaying from the checkpoint")
	}
	if err := a.backfill.start(ctx); err != nil {
		return err
	}
	a.replay.stage = newReplayStage(a.pages)

	// Bound absence-based settlement before replay can adopt additional writes.
	a.settleSeq = a.settles.last()
	close(a.opened)

	// Run admission, reclaim and settlement of earlier unknown writes.
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return a.queue.execute(ctx, a.queued) })
	g.Go(func() error { return a.executeStorageReclaim(ctx) })
	g.Go(func() error { return a.adoptSettles(ctx) })
	g.Go(func() error { return a.executeRetainedRetry(ctx) })

	// Serve the engine once the World is initialized.
	g.Go(func() error { return a.serveEngines(ctx) })
	err = g.Wait()
	return err
}

// errAdapterStopped is returned by a background store asked of an adapter
// whose run ended.
var errAdapterStopped = errors.New("space world adapter stopped")

// waitOpened waits for Execute's claim and loaded roots.
func (a *Adapter) waitOpened(ctx context.Context) error {
	select {
	case <-a.opened:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// endAdmissions supersedes unsent writes and reports other undecided writes as
// durability unknown. Adopted writes stay unsettled for the next adapter.
func (a *Adapter) endAdmissions() {
	// Supersede the ones the queue never passed on.
	waiting := a.queue.drain()
	for _, adm := range waiting {
		a.fail(adm, world.ErrSuperseded)
	}

	// Leave the rest unknown.
	var rest []*spaceAdmission
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		rest = slices.DeleteFunc(slices.Clone(a.pending), func(adm *spaceAdmission) bool { return adm.settle != nil })
	})
	for _, adm := range rest {
		a.fail(adm, durabilityUnknown(adm.receipt.OpHash(), errAdapterStopped))
	}
}

// serve initializes an empty World as an owner and publishes its engine after
// replay reaches the opening order or waits for a missing handler.
func (a *Adapter) serve(ctx context.Context) (*Engine, error) {
	// Capture the opening order to prevent serving older World state.
	snap, err := a.so.GetSharedObjectState(ctx)
	if err != nil {
		return nil, err
	}
	target, err := sobject.ReadOrder(ctx, snap)
	if err != nil {
		return nil, err
	}

	// Serve reads at the opening order or a handler wait; writes still gate.
	var queued bool
	for {
		// Settled is replay installed at the opening order with no operation
		// held: a replay wait, such as on a grant that does not open yet or a
		// missing handler, holds an operation that may initialize or fill the
		// World, so the World is not known to be empty until it applies.
		var reached, waiting, settled bool
		var state *InnerState
		var waitCh <-chan struct{}
		a.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			state, waitCh = a.headState, getWaitCh()
			reached = a.reachedLocked(target)
			waiting = a.replayState.GetWaiting() != nil
			settled = a.installed && reached && !waiting
		})
		if !state.GetHeadRef().GetEmpty() && (reached || waiting) {
			break
		}

		// Initialize a World that replay of the opening order left empty.
		if settled && !queued {
			init, err := a.initOp(ctx)
			if err != nil {
				return nil, err
			}
			if init != nil {
				// Bypasses the write gate, as enqueue says.
				if _, err := a.enqueueOp(init); err != nil {
					return nil, err
				}
			}
			queued = true
		}
		select {
		case <-ctx.Done():
			return nil, context.Canceled
		case <-waitCh:
		}
	}

	// Build the engine at the installed head, noting the World it serves.
	var state *InnerState
	var gen uint64
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		state, gen = a.headState, a.worldGen
	})

	// Open the engine there and publish it.
	cursor, err := a.newCursor(ctx, a.pages, state.GetHeadRef())
	if err != nil {
		return nil, err
	}
	bengine, err := world_block.NewEngine(ctx, a.le, cursor, a.lookupOp, a, a.opts.Verbose, a.engineOptions()...)
	if err != nil {
		cursor.Release()
		return nil, err
	}
	engine := &Engine{Engine: bengine, spaceBackfill: a.backfill, a: a, cursor: cursor}
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.engine, a.readers, a.engineGen = engine, engine, gen
		broadcast()
	})
	return engine, nil
}

// engineOptions returns the options of the engine serve opens. A seeded
// World's first change starts from the root replay writes before it, so a
// local candidate on the empty World is the World every replica replays.
func (a *Adapter) engineOptions() []world_block.EngineOption {
	opts := []world_block.EngineOption{
		world_block.WithRecordedOperations(),
		world_block.WithEmptyRoot(SpaceInitWorldOp().NewRoot()),
	}
	if a.opts.ReaderPinDelay != nil {
		opts = append(opts, world_block.WithReaderPinDelay(*a.opts.ReaderPinDelay))
	}
	return opts
}

// reachedLocked reports whether the installed head is at or past target's
// order. The caller holds bcast.
func (a *Adapter) reachedLocked(target *sobject.OrderEvent) bool {
	return a.headHeight > target.Checkpoint.GetHeight() ||
		(a.headHeight == target.Checkpoint.GetHeight() && a.headPositions >= len(target.Order))
}

// initOp returns the operation that initializes the World when this device
// owns the Space, or nil.
func (a *Adapter) initOp(ctx context.Context) (*WorldOp, error) {
	// Only an owner that is not handing over initializes.
	snap, err := a.so.GetSharedObjectState(ctx)
	if err != nil {
		return nil, err
	}
	own, err := snap.GetOwnership(ctx)
	if err != nil {
		return nil, err
	}
	if !own.Owns(a.so.GetPeerID().String()) {
		return nil, nil
	}

	// Build it.
	initOp, err := NewInitWorldOp(a.opts.InitWorldOp)
	if err != nil {
		return nil, err
	}
	return &WorldOp{Body: &WorldOp_InitWorld{InitWorld: initOp}}, nil
}

// Head returns the installed head.
func (a *Adapter) Head(context.Context) (world.Head, error) {
	var head world.Head
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		head = a.head
	})
	return head, nil
}

// Begin takes the local writer turn at the provisional writer head. It refuses
// nonwriters and departing owners, waits for opening replay, and returns
// *sobject.WriteWait while replay waits.
func (a *Adapter) Begin(ctx context.Context) (world.Turn, error) {
	// Gate before reading the role so reload yields the retryable retirement
	// error, rather than an ended mount's state-read error.
	if err := a.gateWrite(ctx, nil); err != nil {
		return nil, err
	}

	// Refuse a participant that cannot write.
	if err := a.checkWrites(ctx); err != nil {
		return nil, err
	}

	// Take the turn at the writer head.
	release, err := a.turnMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}

	// Hold the base live until the turn ends: the engine decodes it outside
	// its lock before its writer registers, while decide or installHead may
	// move a.writer off it.
	t := &spaceTurn{a: a}
	t.release = sync.OnceFunc(func() {
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			a.turnBase = world.Head{}
		})
		release()
	})
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		t.base = a.writer
		a.turnBase = t.base
		t.base.Durable = t.base.Root.EqualsRef(a.head.Root) && t.base.Seqno == a.head.Seqno
		t.after, t.afterHead = a.writerAdmissionLocked(), a.headState.lastWrite(a.so.GetPeerID().String())
	})
	return t, nil
}

// checkWrites refuses nonwriters and departing owners with tx.ErrNotWrite.
func (a *Adapter) checkWrites(ctx context.Context) error {
	// The role must let the participant write.
	snap, err := a.so.GetSharedObjectState(ctx)
	if err != nil {
		return err
	}
	participant, err := snap.GetParticipantConfig(ctx)
	if err != nil {
		return err
	}
	if !sobject.CanWriteOps(participant.GetRole()) {
		return tx.ErrNotWrite
	}

	// A departing owner writes nothing more.
	own, err := a.ownershipOf(ctx, snap)
	if err != nil {
		return err
	}
	if own.Departing(a.so.GetPeerID().String()) {
		return tx.ErrNotWrite
	}
	return nil
}

// ownershipOf caches ownership by config head.
func (a *Adapter) ownershipOf(ctx context.Context, snap sobject.SharedObjectStateSnapshot) (*sobject.SOOwnership, error) {
	// Reuse the ownership of an unchanged head.
	cfg, err := snap.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	head := cfg.GetConfigChainHash()
	var own *sobject.SOOwnership
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if len(head) != 0 && bytes.Equal(a.ownershipHead, head) {
			own = a.ownership
		}
	})
	if own != nil {
		return own, nil
	}

	// Derive it and keep it for the head.
	own, err = snap.GetOwnership(ctx)
	if err != nil {
		return nil, err
	}
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a.ownership, a.ownershipHead = own, bytes.Clone(head)
	})
	return own, nil
}

// Root returns the encoded World after n positions and a store function.
// The World stays live until store returns. Storage flushes pages outside the
// root lock, then holds the World beside earlier returns since the last install.
func (a *Adapter) Root(ctx context.Context, n int) ([]byte, func(context.Context) error, error) {
	// Wait for the claim.
	if err := a.waitOpened(ctx); err != nil {
		return nil, nil, err
	}

	// Answer only for an applied position, readable from memory.
	r := a.replay
	if n > len(r.positions) {
		return nil, nil, nil
	}
	if n != 0 && n <= r.floor {
		// The World after n left memory unstored: compute it again.
		if err := r.recompute(ctx); err != nil {
			return nil, nil, err
		}
	}
	state, _ := r.stateBefore(n)
	data, err := state.MarshalVT()
	if err != nil {
		return nil, nil, err
	}

	// Keep the World live until its store returns.
	root := state.GetHeadRef().GetRootRef().Clone()
	done, ok := a.startBackground(root)
	if !ok {
		return nil, nil, errAdapterStopped
	}
	store := func(ctx context.Context) error {
		// End with the adapter's run, and free the World's liveness after.
		defer done()
		ctx, cancel := a.backgroundContext(ctx)
		defer cancel()

		// Let the test hold a page store before it touches the root lock.
		if hook := checkpointStoreHook.Load(); hook != nil {
			(*hook)(ctx)
		}

		// Hold the checkpoint World unless replay-base already holds it.
		a.cursors.CountStoredPages(ctx, a.pages, root)
		release, err := a.lockRoots(ctx, root)
		if err != nil {
			return err
		}
		defer release()
		return a.retryMovedLocked(ctx, func() error {
			if refEqual(a.held[RootReplayBase], root) {
				return nil
			}
			return a.addRoot(ctx, &a.checkpointWorlds, root)
		})
	}
	return data, store, nil
}

// Apply reuses a matching local candidate or replays op at index. It publishes
// the resulting head only after replay accounts for every previously applied
// operation, then decides the candidates that head holds.
func (a *Adapter) Apply(ctx context.Context, index int, op *sobject.OrderedOperation) (string, error) {
	// Wait for the claim.
	if err := a.waitOpened(ctx); err != nil {
		return "", err
	}

	// Note the applied operations a reorder put back.
	r := a.replay
	for _, pos := range r.positions[index:] {
		if pos.reason == "" {
			a.missing[string(pos.op.Hash)] = struct{}{}
		}
	}
	r.positions = r.positions[:index]

	// Reuse the local candidate only on its original predecessor.
	adm := a.match(op)
	prev, _ := r.stateBefore(index)
	var adopt *spacePosition
	expected := adm.getExpected()

	// Adopt a candidate whose base and expected write still match.
	if c := adm.getCandidate(); c != nil && op.Refused == "" && refEqual(c.Base, prev.GetHeadRef().GetRootRef()) && prev.expects(op.Inner.GetPeerId(), expected) {
		state := prev.CloneVT()
		state.HeadRef.RootRef = c.Root.Clone()
		state.HeadRef.BucketId = ""
		if expected != nil {
			state = state.withLastWrite(&LastWrite{PeerId: op.Inner.GetPeerId(), OpHash: op.Hash})
		}
		adopt = &spacePosition{state: state, seqno: c.Seqno, payloads: adm.payloads, handlers: adm.handlers}
		if replayCheck {
			r.checkAdopted(ctx, index, op, adopt)
		}
	}

	// Replay with resumable handler, upgrade and storage waits. Transient
	// replay returns failures directly because it has no waiting driver.
	pos, err := r.run(ctx, index, op, adopt)
	var unresolved *unresolvedOpError
	switch {
	case errors.As(err, &unresolved) && a.opts.transient:
		return "", errors.Wrap(ErrUnresolvedOp, unresolved.opTypeID)
	case errors.As(err, &unresolved):
		return "", a.waitForHandler(unresolved)
	case errors.Is(err, ErrUnreadableOp) && !a.opts.transient:
		upgrade := &sobject.SOReplayWait{State: &sobject.SOReplayWait_Upgrade{Upgrade: &sobject.SOReplayWaitUpgrade{}}}
		return "", &sobject.BodyWait{Wait: upgrade, Wake: neverWakes, Err: err}
	case err != nil && !a.opts.transient && ctx.Err() == nil && isReplayGap(err):
		gap := &sobject.SOReplayWait{State: &sobject.SOReplayWait_Gap{Gap: &sobject.SOReplayWaitGap{}}}
		return "", &sobject.BodyWait{Wait: gap, Err: err}
	case err != nil:
		return "", err
	}
	r.positions = append(r.positions, pos)
	delete(a.missing, string(op.Hash))

	// Hold remote payloads so a successor can replay without their author.
	if len(pos.payloads) != 0 {
		if err := a.addPayloads(ctx, pos.payloads, false); err != nil {
			return "", err
		}
	}

	// Publish decisions only after accounting for missing operations.
	if adm != nil {
		a.place(adm, pos, adopt == nil)
	}
	if err := a.noteFence(ctx, op, pos); err != nil {
		return "", err
	}
	if len(a.missing) == 0 {
		if err := a.installHead(ctx); err != nil {
			return "", err
		}
	}

	// Save the cursor when it falls behind.
	if err := a.maybeSaveCursor(ctx); err != nil {
		return "", err
	}
	return pos.reason, nil
}

// Install adopts ev's checkpoint, retains matching replay positions above it,
// and reconciles admission coverage and missing operations from the same event.
func (a *Adapter) Install(ctx context.Context, ev *sobject.OrderEvent, covered int, held *sobject.SOOperationSet) (bool, error) {
	// Wait for the claim.
	if err := a.waitOpened(ctx); err != nil {
		return false, err
	}
	checkpoint := ev.Checkpoint

	// Decode the checkpoint's World.
	r := a.replay
	base := &InnerState{}
	if err := base.UnmarshalVT(checkpoint.GetStateData()); err != nil {
		return false, errors.Wrap(err, "checkpoint World state")
	}

	// Read its seqno.
	seqno, err := r.seqno(ctx, base)
	if err != nil {
		return false, err
	}

	// Retain the replay suffix only when its predecessor matches the checkpoint.
	kept := false
	if covered >= 0 && covered <= len(r.positions) {
		state, _ := r.stateBefore(covered)
		kept = state.EqualVT(base)
		if replayCheck && !kept {
			r.logInstallMismatch(checkpoint.GetHeight(), covered, base, state)
		}
	}
	paid := kept && slices.ContainsFunc(r.positions[:covered], func(pos spacePosition) bool { return len(pos.payloads) != 0 })
	inCheckpoint := a.dropPositions(covered, kept, ev.Set.Get)
	r.base, r.baseSeqno, r.height = base, seqno, checkpoint.GetHeight()
	if len(r.restored) != 0 && !kept && !r.restoredFrom.EqualVT(base) {
		r.restored = nil
	}

	// Release covered payloads while preserving those still above the checkpoint.
	if paid {
		if err := a.resetPayloads(ctx, true); err != nil {
			return false, err
		}
	}

	// Schedule the atomic replay-base and history root move.
	if err := a.trimInBackground(ctx); err != nil {
		return false, err
	}

	// Reconcile checkpoint coverage before dropping unreachable buffered pages,
	// and note a World the checkpoint replaced.
	next, nextSeqno := r.head()
	var refused, unknown []*spaceAdmission
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.installed, a.checkpoint, a.checkpointSeqno = true, base, seqno
		a.noteReplacementLocked(next, nextSeqno)
		refused, unknown = a.installCoverLocked(checkpoint, inCheckpoint, r.positions, a.so.GetPeerID().String(), held.Get)
		broadcast()
	})
	a.decideCovered(refused, unknown)
	a.sweep()
	if len(a.missing) == 0 {
		if err := a.installHead(ctx); err != nil {
			return false, err
		}
	}

	// Save a first cursor for a Space that has none.
	if err := a.maybeSaveCursor(ctx); err != nil {
		return false, err
	}
	return kept, nil
}

// trimPlan is what a trim gathered on the driver goroutine: the base, the
// live Worlds, and the Worlds each history held then, the only ones the trim
// may release.
type trimPlan struct {
	// base is the replay base's World.
	base *block.BlockRef
	// memory and candidates are the live Worlds the trim holds under the
	// cursor and pending roots, without the base.
	memory, candidates []*block.BlockRef
	// live holds the keys of every live World.
	live map[string]struct{}
	// held holds the keys of the Worlds the histories held at the gather.
	held map[string]struct{}
	// seq numbers the plan in gather order.
	seq uint64
}

// releases permits dropping only roots held at gather time that became the
// base or ceased to be live. Roots gained after the gather stay held.
func (p *trimPlan) releases(root *block.BlockRef) bool {
	key := root.MarshalString()
	if _, ok := p.held[key]; !ok {
		return false
	}
	_, live := p.live[key]
	return !live || refEqual(root, p.base)
}

// trimGatherHook, when set, runs in gatherTrim between its read of the held
// Worlds and its gather of the live ones, so a test can hold a World there. A
// production adapter never sets the hook.
var trimGatherHook atomic.Pointer[func()]

// dropPositions keeps the suffix after covered when its World matches the
// checkpoint, returning the covered prefix. Otherwise it drops every position.
// It reconciles missing operations against above in either case.
func (a *Adapter) dropPositions(covered int, kept bool, above func(h []byte) *sobject.SOOperationInner) []spacePosition {
	// Retain the uncovered suffix and reconcile missing operations.
	r := a.replay
	if kept {
		inCheckpoint := r.positions[:covered]
		r.positions = slices.Clone(r.positions[covered:])
		r.floor, r.saved = max(0, r.floor-covered), max(0, r.saved-covered)
		a.noteMissing(nil, above)
		return inCheckpoint
	}

	// Drop them all, noting those replay applies again.
	a.noteMissing(r.positions, above)
	r.positions, r.floor, r.saved = nil, 0, 0
	return nil
}

// noteMissing tracks dropped applied operations still above the checkpoint.
// Only replay or coverage removes a missing hash. above must come from the same
// OrderEvent as the checkpoint: a later event could cover an operation this
// checkpoint lacks and let installHead publish a head that lost it.
func (a *Adapter) noteMissing(dropped []spacePosition, above func(h []byte) *sobject.SOOperationInner) {
	for _, pos := range dropped {
		if pos.reason == "" && above(pos.op.Hash) != nil {
			a.missing[string(pos.op.Hash)] = struct{}{}
		}
	}
	for key := range a.missing {
		if above([]byte(key)) == nil {
			delete(a.missing, key)
		}
	}
}

// newAdmission creates an operation admission with an optional local candidate.
func (a *Adapter) newAdmission(candidate world.Candidate, op []byte, payloads []*block.BlockRef, handlers *PayloadHandlers) *spaceAdmission {
	return &spaceAdmission{a: a, candidate: candidate, op: op, payloads: payloads, handlers: handlers, done: make(chan struct{})}
}

// enqueue queues op after admitted writes; nil is an acknowledgment.
// It bypasses gateWrite because its callers do not choose edits from the head:
// initialization, acknowledgments, fences and root changes replay independently
// of the writer's base. Gating them could stall initialization or reclaim.
func (a *Adapter) enqueue(op []byte) *spaceAdmission {
	adm := a.newAdmission(world.Candidate{}, op, nil, nil)
	a.admit(adm)
	a.queue.push(adm)
	return adm
}

// enqueueOp encodes op and enqueues it.
func (a *Adapter) enqueueOp(op *WorldOp) (*spaceAdmission, error) {
	data, err := op.MarshalVT()
	if err != nil {
		return nil, err
	}
	return a.enqueue(data), nil
}

// admit records adm as pending and makes its candidate the writer head.
func (a *Adapter) admit(adm *spaceAdmission) {
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a.admitLocked(adm)
	})
}

// admitWrite checks replay readiness and admits adm under the same bcast hold,
// so replay cannot start waiting between the check and admission.
func (a *Adapter) admitWrite(ctx context.Context, adm *spaceAdmission) error {
	return a.gateWrite(ctx, func() { a.admitLocked(adm) })
}

// admitLocked records adm as pending and makes its candidate the writer head.
// The caller holds bcast.
func (a *Adapter) admitLocked(adm *spaceAdmission) {
	a.pending = append(a.pending, adm)
	if !adm.candidate.Root.GetEmpty() {
		a.writer = world.Head{Root: adm.candidate.Root, Seqno: adm.candidate.Seqno}
	}
}

// checkpointStoreHook lets a test park checkpoint page storage before it
// takes the root lock. A production adapter never sets the hook.
var checkpointStoreHook atomic.Pointer[func(context.Context)]

// admittedHook, when set, sees each candidate keepAdmitted keeps, so a test can
// check what its writer reported.
var admittedHook atomic.Pointer[func(world.Candidate)]

// heldHook, when set, runs after each hold keepAdmitted takes, with whether the
// hold was ordered, and fails the admission with its error, so a test can
// abandon a write between its hold and its queued state write.
var heldHook atomic.Pointer[func(ordered bool) error]

// forceOrderedHolds, set only by tests, orders the holds of an Adapter opened
// on a SharedObject that does not report ordering its block store's writes.
var forceOrderedHolds atomic.Bool

// forceDeferredMoves, set only by tests, queues the admission root moves of an
// Adapter opened while it is set, as DeferredRootMoveEnv does.
var forceDeferredMoves atomic.Bool

// match finds the pending admission of this exact signed operation. Neither
// identical WorldOp bytes nor a reused local ID proves replay attribution.
func (a *Adapter) match(op *sobject.OrderedOperation) *spaceAdmission {
	// Only this device's operations can match its pending admissions.
	if op.Inner.GetPeerId() != a.so.GetPeerID().String() {
		return nil
	}

	// Match the admission by its published signed receipt hash.
	var out *spaceAdmission
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, adm := range a.pending {
			if adm.receipt.MatchesHash(op.Hash) {
				adm.hash = slices.Clone(op.Hash)
				out = adm
				return
			}
		}
	})
	if out != nil {
		return out
	}

	// Settle a write another adapter sent or left unknown.
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		out = a.adoptReplayedLocked(op)
	})
	return out
}

// getCandidate returns the admission's candidate, or nil for none.
func (s *spaceAdmission) getCandidate() *world.Candidate {
	if s == nil || s.candidate.Root.GetEmpty() {
		return nil
	}
	return &s.candidate
}

// place defers applied admissions until head publication. Refusals supersede a
// candidate replayed on a changed base and reject other operations.
func (a *Adapter) place(adm *spaceAdmission, pos spacePosition, ranAgain bool) {
	// Keep an applied operation for the install.
	if pos.reason == "" {
		own := refEqual(pos.state.GetHeadRef().GetRootRef(), adm.candidate.Root)
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if adm.state == admissionQueued {
				adm.state, adm.ownRoot = admissionPlaced, own
			}
		})
		return
	}

	// Decide a refused one.
	decision := world.Rejected
	var err error
	if ranAgain && pos.op.Refused == "" && adm.getCandidate() != nil {
		decision = world.Superseded
	} else {
		err = errors.Wrap(sobject.ErrRejectedOp, pos.reason)
	}
	a.decide([]*spaceAdmission{adm}, decision, pos.reason, err)
}

// installCoverLocked reconciles placed admissions, proves checkpoint coverage
// from held, and returns refused or unknown admissions for decisions outside
// bcast. The caller holds bcast.
func (a *Adapter) installCoverLocked(
	checkpoint *sobject.SOCheckpointInner,
	inCheckpoint, kept []spacePosition,
	peerID string,
	held func(h []byte) *sobject.SOOperationInner,
) (refused, unknown []*spaceAdmission) {
	a.reconcilePlacedLocked(inCheckpoint, kept)
	a.cover = nextCover(a.cover, checkpoint, peerID, held)
	for _, adm := range a.pending {
		switch a.coverLocked(adm) {
		case coverRefused:
			refused = append(refused, adm)
		case coverUnknown:
			unknown = append(unknown, adm)
		}
	}
	return refused, unknown
}

// coverLocked applies checkpoint coverage to a queued admission with a known
// position. Applied admissions wait for installHead. The caller holds bcast.
func (a *Adapter) coverLocked(adm *spaceAdmission) coverOutcome {
	if adm.state != admissionQueued {
		return coverNone
	}
	outcome := a.cover.outcome(adm.pos)
	if outcome == coverApplied {
		adm.state = admissionCovered
	}
	return outcome
}

// reconcilePlacedLocked preserves evidence for placed admissions: covered
// positions become covered, retained positions stay placed, and others requeue.
// Only replay positions, missing operations or checkpoint proof can justify
// acceptance by installHead. The caller holds bcast.
func (a *Adapter) reconcilePlacedLocked(inCheckpoint, kept []spacePosition) {
	holds := func(positions []spacePosition, hash []byte) bool {
		return slices.ContainsFunc(positions, func(pos spacePosition) bool {
			return pos.reason == "" && bytes.Equal(pos.op.Hash, hash)
		})
	}
	for _, adm := range a.pending {
		if adm.state != admissionPlaced {
			continue
		}
		switch {
		case holds(inCheckpoint, adm.hash):
			adm.state = admissionCovered
		case holds(kept, adm.hash):
		default:
			adm.state = admissionQueued
		}
	}
}

// decideCovered rejects proven refusals and reports unknown coverage with
// ErrDurabilityUnknown and ErrOutcomeHidden; a successor cannot settle it.
func (a *Adapter) decideCovered(refused, unknown []*spaceAdmission) {
	const reason = "refused before the installed checkpoint"
	if len(refused) != 0 {
		a.decide(refused, world.Rejected, reason, errors.Wrap(sobject.ErrRejectedOp, reason))
	}
	for _, adm := range unknown {
		a.fail(adm, durabilityUnknown(adm.receipt.OpHash(), world.ErrOutcomeHidden))
	}
}

// queued handles queue failures and acknowledgments, and decides an operation
// a proven installed checkpoint already covers. In legacy mode it also
// consumes early replay refusals that lacked a matching admission.
func (a *Adapter) queued(adm *spaceAdmission, localID string, pos *sobject.SOOperationPosition, err error) {
	// Keep unknown writes available for settlement rather than resending them.
	switch {
	case errors.Is(err, errBaseUnsigned):
		a.decide([]*spaceAdmission{adm}, world.Superseded, reasonExpectedWrite, nil)
		return
	case errors.Is(err, sobject.ErrStateWriteUnknown):
		if !sobject.ReloadFenceOff {
			a.stopWrites()
		}
		a.fail(adm, durabilityUnknown(adm.receipt.OpHash(), err))
		return
	case errors.Is(err, world.ErrEngineRetired):
		a.fail(adm, err)
		return
	case errors.Is(err, sobject.ErrMountReloading):
		// Nothing was written, and the mount writes nothing more.
		a.stopWrites()
		a.fail(adm, errors.Wrap(world.ErrEngineRetired, err.Error()))
		return
	case err != nil:
		a.fail(adm, err)
		return
	case adm.op == nil:
		a.decide([]*spaceAdmission{adm}, world.Accepted, "", nil)
		return
	}

	// Reconcile the durable position against checkpoint coverage proof.
	var outcome coverOutcome
	var installedHead bool
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Retain coverage proof and check the installed checkpoint.
		adm.pos = pos
		outcome = a.coverLocked(adm)
		installedHead = outcome == coverApplied && a.acceptHeight >= a.cover.height
	})
	switch {
	case outcome == coverRefused:
		a.decideCovered([]*spaceAdmission{adm}, nil)
	case outcome == coverUnknown:
		a.decideCovered(nil, []*spaceAdmission{adm})
	case outcome == coverApplied && installedHead:
		a.decide([]*spaceAdmission{adm}, world.Accepted, "", nil)
	}
}

// Acknowledge waits for a queued acknowledgment after all admitted operations.
func (a *Adapter) Acknowledge(ctx context.Context) error {
	_, err := a.enqueue(nil).WaitDecided(ctx)
	return err
}

// stopWrites fences the serial queue and write gate after an unknown outcome
// or mount reload. Later writes stay unsent until the mount ends, so settlement
// cannot include writes after the unknown. ReloadFenceOff retains the previous
// behavior, allowing those later writes until reload ends the run.
func (a *Adapter) stopWrites() {
	a.queue.stop(world.ErrEngineRetired)
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if !a.reloading {
			a.reloading = true
			broadcast()
		}
	})
}

// fail ends adm with err: its operation never entered the order.
func (a *Adapter) fail(adm *spaceAdmission, err error) {
	a.decide([]*spaceAdmission{adm}, world.Undecided, "", err)
}

// decide removes undecided admissions, recomputes the writer head and wakes
// their waiters after recording their outcomes at the installed head.
func (a *Adapter) decide(adms []*spaceAdmission, decision world.Decision, reason string, err error) {
	// Record the decisions and recompute the writer head.
	var done []*spaceAdmission
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, adm := range adms {
			if adm.state == admissionDecided {
				continue
			}
			// An accepted admission names the reportable head: every
			// Accepted decision follows the acceptHeight that reportable
			// moves with, and a.head may lead it before its retained roots
			// are held.
			head := a.head
			if decision == world.Accepted {
				head = a.reportable
			}
			if decision == world.Accepted && err == nil && adm.candidate.ConfirmDurable != nil {
				adm.candidate.ConfirmDurable(head)
			}
			adm.state, adm.decision, adm.reason, adm.err, adm.head = admissionDecided, decision, reason, err, head
			a.pending = slices.DeleteFunc(a.pending, func(o *spaceAdmission) bool { return o == adm })
			if decision == world.Accepted && !adm.abandoned && !adm.candidate.Root.GetEmpty() {
				if a.accepted == nil {
					a.accepted = make(map[*spaceAdmission]struct{})
				}
				a.accepted[adm] = struct{}{}
			}
			a.settleDecidedLocked(adm)
			done = append(done, adm)
		}
		a.writer = a.writerHeadLocked()
	})

	// Wake the waiters.
	for _, adm := range done {
		close(adm.done)
	}
}

// writerHeadLocked returns the last pending candidate's head or the installed
// head. The caller holds bcast.
func (a *Adapter) writerHeadLocked() world.Head {
	if c := a.writerAdmissionLocked().getCandidate(); c != nil {
		return world.Head{Root: c.Root, Seqno: c.Seqno}
	}
	return a.head
}

// writerAdmissionLocked finds the last pending candidate, or nil for the
// installed head. The caller holds bcast.
func (a *Adapter) writerAdmissionLocked() *spaceAdmission {
	for _, adm := range slices.Backward(a.pending) {
		if adm.getCandidate() != nil {
			return adm
		}
	}
	return nil
}

// installHead publishes the last replay position, holds its retained roots,
// makes the head reportable, then decides the admissions it proves applied.
// It never waits for a head watch: the engine builds its readers on the
// watch's goroutine.
func (a *Adapter) installHead(ctx context.Context) error {
	// Install the head.
	state, seqno := a.replay.head()
	height, positions := a.replay.height, len(a.replay.positions)
	head := world.Head{Root: state.GetHeadRef().GetRootRef().Clone(), Seqno: seqno, Durable: true}
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Advance the replay position even when refusal leaves the World unchanged.
		moved := a.headHeight != height || a.headPositions != positions
		a.headHeight, a.headPositions = height, positions
		changed := !state.EqualVT(a.headState) || a.head.Seqno != seqno
		lowered := !a.head.Root.GetEmpty() && seqno < a.head.Seqno
		if changed && (a.replacing || lowered) {
			a.worldGen++
		}
		a.replacing = false
		if changed {
			a.head, a.headState = head, state
			a.writer = a.writerHeadLocked()
		}
		if changed || moved {
			broadcast()
		}
	})

	// Retry retained-root holds until publication succeeds.
	if err := a.holdRetained(ctx, state.GetRetainedRoots()); err != nil {
		return err
	}

	// Make the head reportable and collect candidates with the finished
	// height atomically, so queued cannot miss both this collection and its
	// immediate-acceptance check.
	var placed []*spaceAdmission
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Confirm exact candidate evidence before any watcher can read this head.
		for _, adm := range a.pending {
			if adm.state == admissionPlaced || adm.state == admissionCovered {
				if adm.candidate.ConfirmDurable != nil {
					adm.candidate.ConfirmDurable(head)
				}
				placed = append(placed, adm)
			}
		}
		if !head.Root.EqualsRef(a.reportable.Root) || head.Seqno != a.reportable.Seqno {
			a.reportable = head
			broadcast()
		}
		a.acceptHeight = height
	})
	if len(placed) != 0 {
		a.decide(placed, world.Accepted, "", nil)
	}
	return nil
}

// buildLookupOp resolves static operation types, then enabled bus handlers.
func (a *Adapter) buildLookupOp() world.LookupOp {
	b := a.opts.Bus
	if a.opts.DisableLookup {
		b = nil
	}
	return a.opts.OpTypes.LookupOn(b, a.le, a.opts.EngineID)
}

// newCursor shares the decoded cache and head transform with linked files and
// stored-page accounting. The transform must be set before reading files.
func (a *Adapter) newCursor(ctx context.Context, store block.StoreOps, head *bucket.ObjectRef) (*bucket_lookup.Cursor, error) {
	// Build the cursor.
	cursor, err := a.cursors.Open(ctx, store, a.bucketID, head)
	if err != nil {
		return nil, err
	}

	// Give the linked files and the stored page count the Space's transform.
	if files := a.so.GetBlockStore().GetFileSegments(); files != nil {
		files.SetTransformer(cursor.GetTransformer())
	}
	return cursor, nil
}
