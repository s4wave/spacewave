package space_world

import (
	"context"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space/world/cursorcodec"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// DeferredRootMoveEnv selects the Spaces whose admission root moves land in the
// admission's durable step instead of the committer's turn. It is read when a
// Space opens, as switchedOn describes.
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
	// turnPipeline owns local write proposal serialization, pending
	// admissions, and unknown-outcome settle fencing.
	turnPipeline
	// backfill keeps a local copy of the World while this device chose it.
	backfill *spaceBackfill
	// backupMtx serializes the moves of the backup root and its hold rows.
	backupMtx csync.Mutex
	// replay holds positions above the checkpoint, owned by the driver goroutine.
	replay *spaceReplay
	// missing blocks head publication until replay replaces reordered operations.
	// The driver goroutine owns it.
	missing map[string]struct{}
	// rootLedger owns every block-ref hold, root-move queue, background store
	// token, and trim serialization.
	rootLedger
	// stateHold tracks the last order Hold saw, owned by the driver goroutine.
	stateHold *payloadState
	// resetPlanned lets tests park a payload reset before it takes rootMtx.
	resetPlanned func()
	// headTable owns bcast-guarded head publication, watches, reader/engine
	// generations, and ownership caching.
	headTable
	// fences maps applied fence hashes to answers.
	fences map[string]*spaceFence
	// expectWrites enables ExpectedWrite when signer receipts are available.
	expectWrites bool
	// orderedHolds selects write ordering for holdAdmitted when the store supports it.
	orderedHolds bool
	// forkWrites runs the writes remote clients rerun on forks; see
	// ForkedWritesEnv.
	forkWrites bool
	// deferMoves queues the admission root moves for the durable step; see
	// DeferredRootMoveEnv.
	deferMoves bool
	// closingCursor saves the replay cursor as a run closes; see
	// ClosingCursorEnv.
	closingCursor bool
	// blockKeys moves the World to the block key of a new key epoch.
	blockKeys blockKeys
	// cover records installed checkpoint coverage, nil before the first install.
	cover *checkpointCover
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
	// gapFetch belongs to the body driver and fetches the block replay
	// stopped at.
	gapFetch *gapFetch
	// runCtx ends every background store when Execute's run ends.
	runCtx context.Context
	// cursorSaving reports that a cursor save runs in the background.
	cursorSaving atomic.Bool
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
		turnPipeline: turnPipeline{queue: &opQueue{so: so}, settles: settles},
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
		forkWrites:      !opts.transient && switchedOn(os.Getenv(ForkedWritesEnv), so.GetSharedObjectID()),
		deferMoves:      !opts.transient && switchedOn(os.Getenv(DeferredRootMoveEnv), so.GetSharedObjectID()),
		closingCursor:   os.Getenv(ClosingCursorEnv) != "off",
		blockKeys:       blockKeys{enabled: !opts.transient && os.Getenv(BlockKeySwitchEnv) != "off", spaceID: so.GetSharedObjectID()},
		fences:          make(map[string]*spaceFence),
		payloadVersions: make(map[string]uint32),
		replayState:     newReplayOpening(),
	}
	if groups, ok := so.(sobject.GroupOperationQueuer); ok && !opts.transient && switchedOn(os.Getenv(GroupedWritesEnv), so.GetSharedObjectID()) {
		a.queue.groups = groups
	}
	switch keepStagedMode {
	case "1":
		a.pages.SetKeepStaged(true)
	case "0":
		a.pages.SetKeepStaged(false)
	default:
		a.pages.SetKeepStagedMaxBytes(defaultKeepStagedMaxBytes)
	}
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
// ctx ends. It drains body calls and background stores, then saves the replay
// cursor at the last position, before releasing the claim.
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

		// Store the kept trees of the stages writers still hold on the pages:
		// a writer may reference one through the next run's engine, whose
		// pages never kept it.
		if err := a.pages.SpillStages(context.WithoutCancel(ctx)); err != nil {
			a.le.WithError(err).Warn("storing the kept trees of open stages failed")
		}

		// Refuse new stores, cancel the running stores and drain their holds.
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			a.stopped = true
		})
		stopRun()
		a.landShutdown(ctx)
		a.waitBackground()

		// Save the last position, from which the next run continues.
		if err := a.saveClosingCursor(ctx); err != nil {
			a.le.WithError(err).Warn("replay cursor not saved at close, the next run replays from the earlier one")
		}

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

	// End the writes serveEngines left undecided, as when it fails to serve
	// after a World replacement. The queue has returned, so none is still being
	// sent, which ending it here could drop from the settle set unread.
	a.endAdmissions()
	return err
}

// errAdapterStopped is returned by a background store asked of an adapter
// whose run ended.
var errAdapterStopped = errors.New("space world adapter stopped")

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
	rekeyed, err := adm.rekeys(prev, op)
	if err != nil {
		return "", err
	}

	// Adopt a candidate whose base, transforms and expected write still match.
	c := adm.getCandidate()
	if c != nil && op.Refused == "" && !rekeyed &&
		refEqual(c.Base, prev.GetHeadRef().GetRootRef()) &&
		prev.expects(op.Inner.GetPeerId(), expected) {
		state := prev.CloneVT()
		if headRef := state.GetHeadRef(); headRef != nil {
			headRef.RootRef = c.Root.Clone()
			headRef.BucketId = ""
		} else {
			state.HeadRefPresence = &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: c.Root.Clone()}}
		}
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
		return "", a.waitForGap(err)
	case err != nil:
		return "", err
	}
	a.endGapFetch()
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
	live map[block.RefKey]struct{}
	// held holds, per history set (cursor, pending, checkpoint), the addSeq
	// of each World the set held at the gather.
	held [3]map[block.RefKey]uint64
	// seq numbers the plan in gather order.
	seq uint64
}

// releases permits dropping the plan's base, which the same move holds under
// replay-base, and roots that history set setIdx held at gather time with no
// intervening addRoot and that ceased to be live. Other roots gained or
// re-added to setIdx after the gather stay held, so a checkpoint store that
// adds the base after the gather still leaves only replay-base holding it.
// The caller holds rootMtx.
func (p *trimPlan) releases(setIdx int, h *rootSet, root *block.BlockRef) bool {
	// The move that drops root holds the base under replay-base.
	if refEqual(root, p.base) {
		return true
	}

	// Keep any root added or re-added to this history set after gatherTrim.
	key := root.Key()
	gatheredSeq, ok := p.held[setIdx][key]
	if !ok || h.addedAt[key] != gatheredSeq {
		return false
	}

	// Release only roots that ceased to be live.
	_, live := p.live[key]
	return !live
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
