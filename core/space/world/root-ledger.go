package space_world

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/world"
)

// rootLedger owns every block-ref hold, root-move queue, background store
// token, and trim serialization for an Adapter.
//
// Invariants:
//   - rootMtx serializes root swaps after lockRoots flushes their pages.
//   - Root moves hold all gatherLive Worlds before releasing old holders.
//   - trimMtx runs background trims one at a time; trimMtx -> rootMtx only.
type rootLedger struct {
	// rootMtx serializes root swaps after lockRoots flushes their pages.
	rootMtx csync.Mutex
	// held maps root names to refs under rootMtx.
	held map[string]*block.BlockRef
	// rootLoads counts the times reloadRootsLocked read held and the root sets
	// again after a drop, under rootMtx.
	rootLoads uint64
	// holdsUnflushed is set while a power loss may undo a root move, because
	// no flushed one followed it: an ordered or queued move, or one an earlier
	// run of the Space left. rootMtx guards it.
	holdsUnflushed bool
	// payloads are the payload roots the replay payloads root holds.
	payloads rootSet
	// retained is the RootRetained root's state machine.
	retained retainedHold
	// cursorWorlds, pendingWorlds and checkpointWorlds hold World histories
	// until checkpoint coverage releases them.
	cursorWorlds, pendingWorlds, checkpointWorlds rootSet
	// imported holds HoldImport roots until replay-base or payloads holds them.
	imported rootSet
	// moves holds the admission root moves deferMoves queued.
	moves *rootMoveQueue
	// heldUnknown logs once that the store cannot report held blocks, so the
	// admission root moves land in the turn.
	heldUnknown sync.Once
	// storing keeps background roots live by token until their stores return.
	// Execute drains these holds before releasing the Space.
	storing map[uint64][]*block.BlockRef
	// storingNext allocates background store tokens.
	storingNext uint64
	// stopped refuses new background stores after Execute ends.
	stopped bool
	// fetching is set while fetchRefused copies blocks.
	fetching atomic.Bool
	// trimMtx runs the background trims one at a time.
	trimMtx csync.Mutex
	// trimSeq orders gathered plans so an older trim cannot move the base back.
	trimSeq atomic.Uint64
}

// startBackground keeps roots live until the idempotent done runs. Execute
// waits for these holds. After Execute stops, it returns false without a hold.
func (a *Adapter) startBackground(roots ...*block.BlockRef) (done func(), ok bool) {
	// Count the store and keep its roots live, unless the run ended.
	var token uint64
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Refuse a store once the run ended, before Execute waits.
		if a.stopped {
			return
		}

		// Register it under its token.
		if a.storing == nil {
			a.storing = make(map[uint64][]*block.BlockRef)
		}
		token, ok = a.storingNext, true
		a.storingNext++
		a.storing[token] = slices.Clone(roots)
	})
	if !ok {
		return func() {}, false
	}

	// Drop them once, waking Execute's wait.
	return func() {
		a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			if _, ok := a.storing[token]; ok {
				delete(a.storing, token)
				broadcast()
			}
		})
	}, true
}

// waitBackground waits until every background store ended.
func (a *Adapter) waitBackground() {
	_ = a.bcast.Wait(context.Background(), func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return len(a.storing) == 0, nil
	})
}

// backgroundContext ends with ctx or Execute. Its ordered root writes may be
// lost on a crash: replay repeats them from the durable operation log.
func (a *Adapter) backgroundContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(kvtx.WithOrderedCommitContext(ctx))
	if a.runCtx != nil {
		stop := context.AfterFunc(a.runCtx, cancel)
		return ctx, func() {
			stop()
			cancel()
		}
	}
	return ctx, cancel
}

// gatherTrim gathers a trim's plan. The driver goroutine calls it.
//
// It reads the held Worlds before it gathers the live ones. Every writer of a
// history makes its World live before it adds the World and keeps it live
// until the add returns: an admission enters pending before holdAdmitted, and
// a checkpoint store starts its background before its add. So a World held
// at the first read and missing from the second ceased to be live, and a
// World added between the reads is not in held, which releases keeps. Read in
// the other order, an admission held between the reads is held but not live,
// and the trim releases the only root that holds its drained pages.
func (a *Adapter) gatherTrim(ctx context.Context) (*trimPlan, error) {
	// Note the Worlds the histories hold now.
	p := &trimPlan{base: a.replay.base.GetHeadRef().GetRootRef(), seq: a.trimSeq.Add(1)}
	release, err := a.lockRootMtx(ctx)
	if err != nil {
		return nil, err
	}
	for i, h := range []*rootSet{&a.cursorWorlds, &a.pendingWorlds, &a.checkpointWorlds} {
		p.held[i] = make(map[block.RefKey]uint64, len(h.roots))
		for _, root := range h.roots {
			key := root.Key()
			p.held[i][key] = h.addedAt[key]
		}
	}
	release()
	if hook := trimGatherHook.Load(); hook != nil {
		(*hook)()
	}

	// Gather the live Worlds, leaving out the base.
	l := a.gatherLive()
	isBase := func(root *block.BlockRef) bool { return refEqual(root, p.base) }
	p.memory = slices.DeleteFunc(dedupRefs(l.memory), isBase)
	p.candidates = slices.DeleteFunc(dedupRefs(l.candidates), isBase)
	p.live = make(map[block.RefKey]struct{}, len(p.memory)+len(p.candidates)+len(l.stored))
	for _, root := range slices.Concat(p.memory, p.candidates, l.stored) {
		p.live[root.Key()] = struct{}{}
	}
	return p, nil
}

// trimBackoffMin and trimBackoffMax bound the waits between the attempts of
// a background trim whose root move failed.
const (
	trimBackoffMin = 250 * time.Millisecond
	trimBackoffMax = 30 * time.Second
)

// trimInBackground runs the newest gathered trim beside apply. Trims serialize
// and retry with backoff. Until its root move, the checkpoint root holds the
// adopted base and replay-base holds the previous one.
func (a *Adapter) trimInBackground(ctx context.Context) error {
	// Gather the plan on the driver goroutine.
	plan, err := a.gatherTrim(ctx)
	if err != nil {
		return err
	}

	// Keep the plan's Worlds live while its background flush runs.
	done, ok := a.startBackground(slices.Concat(plan.memory, plan.candidates, []*block.BlockRef{plan.base})...)
	if !ok {
		return nil
	}
	go func() {
		defer done()
		ctx, cancel := a.backgroundContext(ctx)
		defer cancel()
		a.runTrimNewest(ctx, plan)
	}()
	return nil
}

// runTrimNewest runs plan under the trim turn while it is the newest plan
// gathered, trying again with backoff after a failure until ctx ends.
func (a *Adapter) runTrimNewest(ctx context.Context, plan *trimPlan) {
	delay := trimBackoffMin
	for {
		// Run it under the trim turn unless a newer plan was gathered.
		release, err := a.trimMtx.Lock(ctx)
		if err != nil {
			return
		}
		if plan.seq < a.trimSeq.Load() {
			release()
			return
		}
		err = a.runTrim(ctx, plan)
		release()
		if err == nil || ctx.Err() != nil {
			return
		}

		// Wait out the backoff, then try again.
		a.le.WithError(err).Warn("histories not trimmed after the install, trying again")
		select {
		case <-ctx.Done():
			return
		//gostyle:timer backoff
		case <-time.After(delay):
		}
		delay = min(2*delay, trimBackoffMax)
	}
}

// runTrim atomically replaces released history roots with the live Worlds.
// In-memory Worlds may reference stored pages held only by those histories, so
// the same move stores and holds them under cursor or pending. Stored Worlds
// stay in their histories. Imported roots leave only when held elsewhere.
// Cost per install: one indexed pass over live Worlds and one root move.
func (a *Adapter) runTrim(ctx context.Context, p *trimPlan) error {
	// Take the root lock, keeping what the plan does not release for each
	// history set.
	reach := slices.Concat(p.memory, p.candidates, []*block.BlockRef{p.base})
	a.cursors.CountStoredPages(ctx, a.pages, reach...)
	release, err := a.lockRoots(ctx, reach...)
	if err != nil {
		return err
	}
	defer release()
	return a.retryMovedLocked(ctx, func() error {
		// Read the roots an import appended since the last move.
		if err := a.readImportLocked(ctx); err != nil {
			return err
		}

		// Release imports only from current holds under rootMtx, never from a
		// plan that predates an import append.
		keepImported := func(root *block.BlockRef) bool {
			return !refEqual(root, p.base) && !a.payloads.holds(root)
		}
		sets := []*rootSet{&a.cursorWorlds, &a.pendingWorlds, &a.checkpointWorlds, &a.imported}
		keepSet := [3]func(*block.BlockRef) bool{
			func(root *block.BlockRef) bool { return !p.releases(0, &a.cursorWorlds, root) },
			func(root *block.BlockRef) bool { return !p.releases(1, &a.pendingWorlds, root) },
			func(root *block.BlockRef) bool { return !p.releases(2, &a.checkpointWorlds, root) },
		}
		moved := !refEqual(a.held[RootReplayBase], p.base)
		var releasesHistory bool
		for i := range keepSet {
			if sets[i].releases(keepSet[i]) {
				releasesHistory = true
				break
			}
		}
		if !moved && !releasesHistory && !a.imported.releases(keepImported) {
			return nil
		}

		// Hold the live Worlds, release the rest and move the base together.
		next := [][]*block.BlockRef{
			a.cursorWorlds.held(keepSet[0], p.memory),
			a.pendingWorlds.held(keepSet[1], p.candidates),
			a.checkpointWorlds.held(keepSet[2], nil),
			a.imported.held(keepImported, nil),
		}
		return a.setRootSets(ctx, sets, next, nil, block.NamedRoot{Name: RootReplayBase, Ref: p.base, History: true})
	})
}

// keepAdmitted keeps candidate blocks and holds their roots before queueing.
// Overflow blocks stay staged until the move holding them lands. In-memory
// puts do not open an overflow stage.
func (a *Adapter) keepAdmitted(ctx context.Context, adm *spaceAdmission) error {
	// Show the candidate to a test that asked to see it.
	if hook := admittedHook.Load(); hook != nil {
		(*hook)(adm.candidate)
	}
	overflow := a.pages.OpenOverflowStage()
	release := overflow.Release
	if _, err := overflow.PutBlockBatch(ctx, adm.candidate.Entries); err != nil {
		release()
		return err
	}

	// Hold the roots. The overflow stage holds the blocks it stored until the
	// admission's newest move lands.
	if err := a.holdTurn(ctx, adm, overflow.Stored(), release); err != nil {
		return err
	}

	// Let a test abandon the write after its hold.
	if hook := heldHook.Load(); hook != nil {
		return (*hook)(a.orderedHolds)
	}
	return nil
}

// holdTurn holds adm's roots, then runs release once the moves that hold
// them land. With deferMoves the hold is a turn a drop fails, so adm never
// relies on holds a drop released: those of queued moves, and the overflow
// stage of the candidate it built on. A staged candidate's moves are landed
// or dropped before return, whether the hold failed or not, while the
// writer's stage still holds the pages it drained.
func (a *Adapter) holdTurn(ctx context.Context, adm *spaceAdmission, stored bool, release func()) error {
	// Without deferMoves each swap is durable on return.
	if !a.deferMoves {
		defer release()
		return a.holdAdmitted(ctx, adm, stored)
	}

	// Hold in a turn that inherits a drop of the candidate it built on.
	var base *admissionMoves
	if adm.after != nil {
		base = &adm.after.moves
	}
	err := a.moves.join(&adm.moves, base)
	if err == nil {
		err = a.moves.depend(&adm.moves, a.holdAdmitted(ctx, adm, stored))
	}
	if !a.moves.releaseWith(&adm.moves, release) {
		release()
	}
	if adm.candidate.Staged {
		if lerr := a.moves.landTurn(ctx, a.pages, &adm.moves); err == nil {
			err = lerr
		}
	}
	return err
}

// holdAdmitted holds payloads and spilled candidate Worlds before queueing.
// Each swap stores only the writer's pages and takes rootMtx only for the swap.
//
// A hold must be durable by its operation's state write. With orderedHolds,
// BlockWriteOrderer keeps a crash prefix: a lost hold also loses its operation.
// Without ordering, each swap is durable on return. With deferMoves, the swaps
// queue and landQueued lands them before the state write; keepAdmitted lands
// those of a staged candidate in the turn. Replay and reset holds cover
// already durable operations and therefore always commit durably. Background
// World holds can commit ordered because replay can rebuild them.
func (a *Adapter) holdAdmitted(ctx context.Context, adm *spaceAdmission, stored bool) error {
	// Order the swaps behind the operation's state write when it orders them.
	if a.orderedHolds {
		ctx = kvtx.WithOrderedCommitContext(ctx)
	}

	// Queue the swaps for the admission, so a drop fails it with them.
	if a.deferMoves {
		ctx = withQueuing(ctx, &adm.moves)
	}

	// Protect payloads before queueing their operation. A refusal fetches the
	// blocks this device lacks, for the writer's next try.
	if len(adm.payloads) != 0 {
		if err := a.addPayloads(ctx, adm.payloads, true); err != nil {
			if errors.Is(err, block.ErrRootNotHeld) {
				a.fetchRefused(adm.payloads)
			}
			return err
		}
	}

	// Protect spilled candidates beside earlier pending Worlds.
	if (!stored && !adm.candidate.Staged && !a.pages.Full()) || adm.candidate.Root.GetEmpty() {
		return nil
	}
	a.cursors.CountStoredPages(ctx, a.pages, adm.candidate.Root)
	release, err := a.lockRoots(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Kept pages, open stages and live-World holds protect these blocks.
	// RequireHeld would refuse their boundary blocks at zero on the free queue.
	return a.addRoot(ctx, &a.pendingWorlds, adm.candidate.Root)
}

// moveRoots stores reachable kept pages and swaps roots from their held values.
func (a *Adapter) moveRoots(ctx context.Context, entries []*block.PutBatchEntry, roots ...block.NamedRoot) error {
	// Flush additional reachable pages before locking for the root swap.
	var reach []*block.BlockRef
	inBatch := func(ref *block.BlockRef) bool {
		return slices.ContainsFunc(entries, func(e *block.PutBatchEntry) bool { return refEqual(e.Ref, ref) })
	}
	for _, e := range entries {
		reach = append(reach, slices.DeleteFunc(slices.Clone(e.Refs), inBatch)...)
	}
	for _, root := range roots {
		if !inBatch(root.Ref) {
			reach = append(reach, root.Ref)
		}
	}
	release, err := a.lockRoots(ctx, reach...)
	if err != nil {
		return err
	}
	defer release()
	return a.moveRootsLocked(ctx, entries, roots...)
}

// lockRoots flushes reach outside rootMtx, then locks only for the root swap.
// Release unlocks before ending the flush. Any additional reachable pages are
// stored by the swap itself. A transient replay skips the flush. A root no
// source serves fails it with block.ErrUnavailable. A root no store holds is
// left to the swap, which fails unless it stores that block.
func (a *Adapter) lockRoots(ctx context.Context, reach ...*block.BlockRef) (func(), error) {
	release, unavailable, _, err := a.lockRootsServed(ctx, reach)
	if err == nil && len(unavailable) != 0 {
		release()
		return nil, unavailableRootErr(unavailable)
	}
	return release, err
}

// lockRootsServed is lockRoots returning, instead of failing, the roots the
// flush pinned nowhere: those no source served, and those no store holds.
func (a *Adapter) lockRootsServed(ctx context.Context, reach []*block.BlockRef) (release func(), unavailable, absent []*block.BlockRef, err error) {
	// Store the pages outside the lock.
	endFlush := func() {}
	if !a.opts.transient && len(reach) != 0 {
		if endFlush, unavailable, absent, err = a.pages.Flush(ctx, reach); err != nil {
			return nil, nil, nil, err
		}
	}

	// Take the lock for the swap.
	unlock, err := a.lockRootMtx(ctx)
	if err != nil {
		endFlush()
		return nil, nil, nil, err
	}
	return func() {
		unlock()
		endFlush()
	}, unavailable, absent, nil
}

// noteHeld records what moves hold, once they landed or queued.
func (a *Adapter) noteHeld(moves []block.NamedRoot) {
	for _, root := range moves {
		if root.Ref.GetEmpty() {
			delete(a.held, root.Name)
			continue
		}
		a.held[root.Name] = root.Ref.Clone()
	}
}

// loadRoots reads the roots an earlier run held.
func (a *Adapter) loadRoots(ctx context.Context) error {
	// Take the root lock.
	release, err := a.rootMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Read each root, and the payloads and Worlds their blocks reference. An
	// earlier run in this process may have left its last moves unflushed.
	a.holdsUnflushed = true
	if err := a.readHeldRoots(ctx, heldRootNames); err != nil {
		return err
	}
	if err := a.readRootSets(ctx); err != nil {
		return err
	}
	return a.readRetained(ctx)
}

// readHeldRoots loads names into held under the caller's rootMtx hold.
func (a *Adapter) readHeldRoots(ctx context.Context, names []string) error {
	for _, name := range names {
		ref, err := a.pages.GetRoot(ctx, name)
		if err != nil {
			return err
		}
		if ref.GetEmpty() {
			delete(a.held, name)
			continue
		}
		a.held[name] = ref
	}
	return nil
}

// readRootSets loads histories and payloads under the caller's rootMtx hold.
func (a *Adapter) readRootSets(ctx context.Context) error {
	for _, h := range []*rootSet{&a.cursorWorlds, &a.pendingWorlds, &a.checkpointWorlds, &a.imported, &a.payloads} {
		if err := a.readRootSet(ctx, h); err != nil {
			return err
		}
	}
	return nil
}

// ownRoots belong exclusively to the Adapter. A competing move makes its held
// view stale and must fail rather than overwrite that writer.
var ownRoots = []string{
	RootReplayBase,
	RootCheckpoint,
	RootReplayCursor,
	RootReplayPayloads,
	RootPending,
}

// retryMovedLocked retries ErrRootMoved only for an import append that still
// reaches the held import root within maxRootLinks. Every ownRoot must match.
// HoldImport only appends, so the retry keeps all previously held roots and reads
// the added ones before release decisions. Any other move could have released a
// needed root and must fail. The caller holds rootMtx.
func (a *Adapter) retryMovedLocked(ctx context.Context, move func() error) error {
	// Move, and return unless another writer moved a root first.
	err := move()
	if !errors.Is(err, block.ErrRootMoved) {
		return err
	}

	// Fail unless the import root is the only root that moved.
	for _, name := range ownRoots {
		ref, rerr := a.pages.GetRoot(ctx, name)
		if rerr != nil {
			return rerr
		}
		if !refEqual(ref, a.held[name]) {
			return err
		}
	}
	imported, rerr := a.pages.GetRoot(ctx, RootImport)
	if rerr != nil {
		return rerr
	}
	appended, rerr := a.appendsTo(ctx, imported, a.held[RootImport])
	if rerr != nil {
		return rerr
	}
	if !appended {
		return err
	}

	// Read the import root again and move once more.
	if err := a.readImportLocked(ctx); err != nil {
		return err
	}
	return move()
}

// readImportLocked refreshes the import chain after HoldImport appends.
// Cost: one root read per trim and one chain read after an append.
// The caller holds rootMtx.
func (a *Adapter) readImportLocked(ctx context.Context) error {
	// Leave the roots in memory when the stored root has not moved.
	ref, err := a.pages.GetRoot(ctx, RootImport)
	if err != nil {
		return err
	}
	if refEqual(ref, a.held[RootImport]) {
		return nil
	}

	// Read the moved chain.
	if err := a.readHeldRoots(ctx, []string{RootImport}); err != nil {
		return err
	}
	return a.readRootSet(ctx, &a.imported)
}

// appendsTo proves ref differs from and reaches held within maxRootLinks.
// The caller holds rootMtx.
func (a *Adapter) appendsTo(ctx context.Context, ref, held *block.BlockRef) (bool, error) {
	if refEqual(ref, held) {
		return false, nil
	}
	for range maxRootLinks {
		if ref.GetEmpty() {
			return false, nil
		}
		data, err := a.readRootBlock(ctx, RootImport, ref)
		if err != nil {
			return false, err
		}
		msg := &HeldRoots{}
		if err := msg.UnmarshalVT(data); err != nil {
			return false, err
		}
		ref = msg.GetPrev()
		if refEqual(ref, held) {
			return true, nil
		}
	}
	return false, nil
}

// addPayloads holds payloads before queueing or after remote replay. Local
// writers require an existing hold because a released stage may have left its
// tree available to collection. Root swaps store only the writer's pages.
func (a *Adapter) addPayloads(ctx context.Context, extra []*block.BlockRef, requireHeld bool) error {
	release, err := a.lockRoots(ctx)
	if err != nil {
		return err
	}
	defer release()
	return a.appendRoots(ctx, &a.payloads, extra, requireHeld)
}

// flushPayloads makes the holds of payloads durable, which the payload set holds
// already. With orderedHolds a hold may still be only ordered: durable no later
// than the state write of the admission that made it. An operation another
// device wrote can have been durable before that hold, so a power loss could
// keep the operation and lose the hold. An operation this device wrote follows
// its own hold, and needs no flush. It commits only while an earlier root move
// is unflushed, by listing payloads again in a new block of the set.
func (a *Adapter) flushPayloads(ctx context.Context, payloads []*block.BlockRef) error {
	// Without orderedHolds every hold is durable once it lands.
	if !a.orderedHolds || len(payloads) == 0 {
		return nil
	}
	release, err := a.lockRoots(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Land the queued moves that hold them, then commit one flushed move.
	h := &a.payloads
	if err := a.settleHeld(ctx, h, payloads); err != nil {
		return err
	}
	if !a.holdsUnflushed {
		return nil
	}
	ctx = kvtx.WithDurableCommitContext(ctx)
	if h.links >= maxRootLinks {
		return a.compactRoots(ctx, h)
	}
	return a.linkRoots(ctx, h, dedupRefs(payloads), false)
}

// sweep drops the kept pages no live World reaches: the replay base's, the
// live Worlds' in memory, their payloads and retained roots, and the queued
// root moves', whose landing stores the pages they reach.
func (a *Adapter) sweep() {
	// Mark the pages kept so far, then gather the live Worlds: a page kept
	// after the mark may belong to a candidate admitted meanwhile.
	mark := a.pages.SweepMark()
	l := a.gatherLive()

	// Drop the pages none of them reaches.
	base := a.replay.base.GetHeadRef().GetRootRef()
	a.pages.Sweep(slices.Concat([]*block.BlockRef{base}, l.memory, l.candidates, l.payloads, l.retained, a.moves.refs()), mark)
}

// refsEntry encodes msg as a block whose outgoing refs are refs.
func refsEntry(msg interface{ MarshalVT() ([]byte, error) }, refs []*block.BlockRef) (*block.PutBatchEntry, error) {
	// Encode the message.
	data, err := msg.MarshalVT()
	if err != nil {
		return nil, err
	}

	// Address it with its refs.
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		return nil, err
	}
	return &block.PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true}, nil
}

// refEqual reports whether a and b reference the same block, or both none.
func refEqual(a, b *block.BlockRef) bool {
	if a.GetEmpty() || b.GetEmpty() {
		return a.GetEmpty() == b.GetEmpty()
	}
	return a.EqualsRef(b)
}

// _ verifies the Adapter's body and authority contracts.
var (
	_ world.Authority = (*Adapter)(nil)
	_ sobject.Body    = (*Adapter)(nil)
)
