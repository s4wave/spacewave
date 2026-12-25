package world_block

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	trace "github.com/s4wave/spacewave/db/traceutil"
	"github.com/s4wave/spacewave/db/world"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	"github.com/s4wave/spacewave/net/peer"
)

// errForkConflict ends a forked write whose reads another commit changed, so
// its caller runs the write again on the newer World.
var errForkConflict = errors.Wrap(world.ErrSuperseded, "another write changed what this write read")

// ForkedWriteStats counts the outcomes of the leased writes of one World since
// the process started.
type ForkedWriteStats struct {
	// Committed counts forked writes whose reads still held at commit.
	Committed atomic.Uint64
	// Touched counts forked writes refused because a commit changed their
	// reads.
	Touched atomic.Uint64
	// Unlisted counts forked writes refused because the changes since their
	// fork could not be listed.
	Unlisted atomic.Uint64
	// Held counts leased writes that held the writer from open, because their
	// client does not rerun them or they lost every forked try.
	Held atomic.Uint64
}

// forkedWriteStats holds each World's *ForkedWriteStats by name.
var forkedWriteStats sync.Map

// GetForkedWriteStats returns the counts of the World called name, which
// outlive each engine that serves it.
func GetForkedWriteStats(name string) *ForkedWriteStats {
	stats, _ := forkedWriteStats.LoadOrStore(name, &ForkedWriteStats{})
	return stats.(*ForkedWriteStats)
}

// EachForkedWriteStats calls cb with the name and the counts of every World
// that forks writes.
func EachForkedWriteStats(cb func(name string, stats *ForkedWriteStats)) {
	forkedWriteStats.Range(func(name, stats any) bool {
		cb(name.(string), stats.(*ForkedWriteStats))
		return true
	})
}

// forkedTx is a write that runs on a private fork of the published head
// without the writer slot, so its client's round trips keep no other writer
// waiting. Commit takes the slot, checks that no commit since the fork changed
// what the write read, and applies the recorded operations to the newest World.
// ForkedWrite.tla models it.
//
// Invariant: a committed write read only values the World it commits onto
// still holds, so it is serializable at its commit. The check needs a change
// summary for every candidate from the turn's base back to the fork's root. A
// World root names its content, so a summary listing the changes from one root
// to the next is true of those roots whether or not the candidate it came from
// was accepted. A missing or unknown summary refuses the write.
type forkedTx struct {
	// WorldState records each operation and applies it to the tracked fork.
	*world_block_tx.WorldState
	// tracked is the fork, recording its reads.
	tracked *trackedFork
}

// trackedFork is a write fork that records what is read through it, including
// the reads of the operations applied to it.
type trackedFork struct {
	world.TrackedWorldState
	// fork holds the writes. It is registered in Engine.forks, not in the
	// writer slot. Its lease ends it when its client goes quiet.
	fork *EngineTx
	// reads is what the write read.
	reads *world.ReadSet
	// author restores the author of the authenticated operations applied, for
	// their replay, or is nil.
	author func(context.Context) context.Context
	// sender sent the authenticated operations applied.
	sender peer.ID
}

// ForksWrite reports whether a write opened with ctx runs on a fork: a leased
// write whose client reruns it, on an engine built with WithForkedWrites.
func (e *Engine) ForksWrite(ctx context.Context) bool {
	return e.forkedWrites != nil && e.recordOps && world.Reruns(ctx) && world.WriterLease(ctx) > 0
}

// newForkedTx opens a write on a private fork of the published head.
func (e *Engine) newForkedTx(ctx context.Context) (*forkedTx, error) {
	// Fork the published head.
	fork, err := e.openFork(ctx)
	if err != nil {
		return nil, err
	}

	// Record operations above the read tracking.
	reads := world.NewReadSet()
	tracked := &trackedFork{TrackedWorldState: reads.TrackWorldState(fork), fork: fork, reads: reads}
	rec, err := world_block_tx.NewWorldState(ctx, tracked, true)
	if err != nil {
		fork.Discard()
		return nil, err
	}
	return &forkedTx{WorldState: rec, tracked: tracked}, nil
}

// openFork opens a leased write transaction on the published head outside the
// writer slot. It holds that head as a read snapshot does, so its blocks stay
// readable until the write ends. Close joins an open in flight through opening
// and ends a registered fork, unless its commit is under way.
func (e *Engine) openFork(ctx context.Context) (*EngineTx, error) {
	// Count the open so Close joins it, unless the Engine has closed.
	snap := e.snapBcast.Lock()
	if e.snapClosed {
		snap.Unlock()
		return nil, e.closedErr()
	}
	e.opening++
	snap.Unlock()
	defer func() {
		snap := e.snapBcast.Lock()
		e.opening--
		snap.Broadcast()
		snap.Unlock()
	}()

	// Hold the published head.
	head := e.acquireHead()
	if head == nil {
		return nil, e.closedErr()
	}

	// Buffer the fork's writes over a stage that an early drain writes under.
	staged, releaseStage, err := e.openDrainStage(ctx)
	if err != nil {
		head.release()
		return nil, err
	}
	buffered := block.NewBufferedStoreWithSettings(ctx, staged, &block.BufferedStoreSettings{RecordWrites: true})

	// Build the fork owning the head, the stage and the buffer.
	root := head.cloneRoot()
	ws, err := e.newWorldState(ctx, false, root, buffered, worldStateHolds{
		release: func() {
			releaseStage()
			root.Release()
			head.release()
		},
		buffer: buffered,
	}, head.rootBlock)
	if err != nil {
		return nil, err
	}
	fork := newEngineTx(e, NewTx(ws))
	fork.baseHeadRef = head.cloneRef()
	fork.refusal = world.FirstTryRefusal(ctx)

	// Register it for Close and start its lease, unless the Engine closed
	// meanwhile.
	locked := e.bcast.Lock()
	closed := e.closed
	if !closed {
		e.forks[fork] = struct{}{}
		fork.startLease(world.WriterLease(ctx))
	}
	locked.Unlock()
	if closed {
		fork.writeTx.Discard()
		return nil, e.closedErr()
	}
	return fork, nil
}

// TakeSetRoots returns the object roots set since the last call.
func (t *trackedFork) TakeSetRoots() []*block.BlockRef { return t.fork.TakeSetRoots() }

// ApplyWorldOp applies op through the tracked state, so the ReadSet names what
// the operation read.
func (t *trackedFork) ApplyWorldOp(ctx context.Context, op world.Operation, sender peer.ID) (uint64, bool, error) {
	// Refuse an invalid operation.
	if op == nil {
		return 0, false, world.ErrEmptyOp
	}
	if err := world.ValidateOp(op); err != nil {
		return 0, false, err
	}

	// Keep the author an authenticated operation runs as for its replay.
	if _, authenticated := op.(world.AuthenticatedOperation); authenticated {
		person, owner := world.OperationPersonFromContext(ctx), world.OperationOwnerFromContext(ctx)
		t.sender = sender
		t.author = func(ctx context.Context) context.Context {
			return world.WithOperationOwner(world.WithOperationPerson(ctx, person), owner)
		}
	}

	// Keep the lease from ending the write while the operation runs.
	resume, err := t.fork.pauseLease()
	if err != nil {
		return 0, false, err
	}
	defer resume()

	// Apply it as WorldState.ApplyWorldOp does.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sysErr, err := op.ApplyWorldOp(ctx, t.fork.engine.le, world.GuardOpWorldState(ctx, t), sender)
	if sysErr, err = world.GuardOpResult(ctx, sysErr, err); err != nil {
		return 0, sysErr, err
	}
	seqno, err := t.fork.GetSeqno(ctx)
	return seqno, err != nil, err
}

// SetChangelogDisabled switches the fork's changelog for an operation applied
// to it, as WorldState.SetChangelogDisabled does for one a held write applies.
func (t *trackedFork) SetChangelogDisabled(ctx context.Context, disable bool) (changed bool, err error) {
	err = t.fork.performOp(ctx, func(tx *Tx) error {
		var err error
		changed, err = tx.setChangelogDisabled(ctx, disable)
		return err
	})
	return changed, err
}

// StageWorldState returns a stage over the fork's storage.
func (t *trackedFork) StageWorldState(context.Context) (world.WorldStage, error) {
	return world.NewTransactionStage(t), nil
}

// AccessWorldState gives an empty ref an empty cursor rather than the World
// root, so building a new object reads nothing of the World.
func (t *trackedFork) AccessWorldState(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error {
	// A named ref reads that immutable value.
	if !ref.GetEmpty() {
		return t.fork.AccessWorldState(ctx, ref, cb)
	}

	// Keep the lease from ending the write while the caller uses the cursor, as
	// a held write does.
	resume, err := t.fork.pauseLease()
	if err != nil {
		return err
	}
	defer resume()

	// Build the empty cursor over the fork's storage.
	cursor, err := t.fork.BuildStorageCursor(ctx)
	if err != nil {
		return err
	}
	defer cursor.Release()
	return cb(cursor)
}

// Commit applies the recorded operations to the newest World if every value
// the write read is unchanged there, and returns world.ErrSuperseded if not.
func (t *forkedTx) Commit(ctx context.Context) error {
	// Trace the commit, and claim the fork from its lease and from Close.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/forked-tx/commit")
	defer task.End()
	fork := t.tracked.fork
	if fork.refusal != nil {
		t.Discard()
		return fork.refusal
	}
	if err := fork.claimFork(); err != nil {
		t.WorldState.Discard()
		return err
	}
	defer fork.releaseFork()

	// Close the recorder. A write that changed nothing read the published head.
	if err := t.WorldState.Commit(ctx); err != nil {
		return err
	}
	batch := t.GetTxBatch()
	if len(batch.GetTxs()) == 0 {
		return nil
	}

	// Borrow the blocks the recorded operations reference before taking the
	// slot. The fork stays open until the commit ends, so its stage holds any
	// block it drained early.
	recorded := t.PayloadRoots()
	payloads, err := fork.writeTx.state.takeReachable(ctx, recorded...)
	if err != nil {
		return err
	}
	defer payloads.Complete(nil)

	// Give up when the engine closes, since Close waits for this commit.
	engine := fork.engine
	applyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(engine.closing, cancel)
	defer stop()

	// Give up on the writer slot also when the caller stops waiting for it.
	openCtx, cancelOpen := context.WithCancel(applyCtx)
	defer cancelOpen()
	wait := world.CommitWait(ctx)
	defer context.AfterFunc(wait, cancelOpen)()

	// Take the slot at the newest World. It is not leased: no client drives it.
	err = wait.Err()
	var etx *EngineTx
	if err == nil {
		etx, err = engine.NewBlockEngineTransaction(openCtx, true)
	}
	if err != nil && wait.Err() != nil && ctx.Err() == nil && engine.closing.Err() == nil {
		return world.ErrCommitWaitEnded
	}

	// Apply the operations.
	if err == nil {
		if err = t.replay(applyCtx, etx, batch, payloads, recorded); err != nil {
			turn := etx.currentTurn()
			etx.Discard()
			if turn != nil && errors.Is(err, errForkConflict) {
				engine.awaitBase(openCtx, turn)
			}
		}
	}
	if err != nil {
		if engine.closing.Err() != nil && ctx.Err() == nil {
			return engine.closedErr()
		}
		return err
	}

	// Commit as any write does. Close no longer cancels it: from here the
	// engine transaction ends its own wait.
	stop()
	if err := etx.Commit(ctx); err != nil {
		return err
	}
	engine.forkedWrites.Committed.Add(1)
	return nil
}

// replay checks the write's reads against the World etx builds on, then
// applies the recorded operations to it.
func (t *forkedTx) replay(ctx context.Context, etx *EngineTx, batch *world_block_tx.TxBatch, payloads *block.PendingBatch, recorded []*block.BlockRef) error {
	// Check the reads against every candidate since the fork.
	engine := etx.engine
	switch touched, listed := engine.readsTouched(t.tracked.reads, t.tracked.fork.baseHeadRef.GetRootRef(), etx.baseHeadRef.GetRootRef()); {
	case !listed:
		engine.forkedWrites.Unlisted.Add(1)
		return errForkConflict
	case touched:
		engine.forkedWrites.Touched.Add(1)
		return errForkConflict
	}

	// Propose the batch as the Candidate's Operation, with its payloads.
	if err := etx.setOperation(batch, recorded); err != nil {
		return err
	}
	etx.forkDrained = payloads.Drained
	if _, err := etx.writeTx.state.ownedStore.PutBlockBatch(ctx, payloads.Entries); err != nil {
		return err
	}

	// Apply the operations as their author.
	if t.tracked.author != nil {
		ctx = t.tracked.author(ctx)
	}
	if _, err := (&world_block_tx.TxBatch{Txs: batch.GetTxs()}).ExecuteTx(ctx, t.tracked.sender, engine.lookupOp, etx); err != nil {
		return errors.Wrap(err, "replay forked write")
	}
	return nil
}

// awaitBase waits until readers reach the World that turn's writer was built
// on, which refused a fork, so the caller's next fork starts past the change
// that refused this one. That World may be a candidate the Authority has not
// decided, and a fork opened before then would lose to it again. The wait ends
// early when the Authority refuses the candidate, since no reader reaches it,
// and with ctx or the durability budget. It runs after the writer and turn
// ended, so other writers proceed.
func (e *Engine) awaitBase(ctx context.Context, turn world.Turn) {
	ctx, cancel := WithDurabilityTimeout(ctx)
	defer cancel()
	if decision, err := turn.WaitBase(ctx); err == nil && decision == world.Accepted {
		_, _ = e.WaitSeqno(ctx, turn.Base().Seqno)
	}
}

// currentTurn returns the write's Authority turn, or nil once the write ended,
// as when Close detached it.
func (e *EngineTx) currentTurn() world.Turn {
	locked := e.engine.bcast.Lock()
	defer locked.Unlock()
	return e.turn
}

// Discard drops the recorded operations and the fork.
func (t *forkedTx) Discard() {
	t.WorldState.Discard()
	t.tracked.fork.Discard()
}

// claimFork gives a fork to its commit, so neither its lease nor Close ends
// it, and makes Close wait for releaseFork. It returns why the fork already
// ended.
func (e *EngineTx) claimFork() error {
	// Claim it from the lease and Discard.
	if e.rel.Swap(true) {
		return e.endedErr()
	}
	e.stopLease()

	// Claim it from Close, which detaches a fork without reading rel.
	locked := e.engine.bcast.Lock()
	defer locked.Unlock()
	if _, ok := e.engine.forks[e]; !ok {
		return e.endedErr()
	}
	e.committing = true
	e.engine.committing++
	return nil
}

// releaseFork ends a fork claimFork claimed.
func (e *EngineTx) releaseFork() {
	e.retireWrite()
	e.engine.finishCommit()
}

// readsTouched reports whether a candidate between the World roots from and to
// changed what reads holds. listed is false when a candidate's changes are not
// retained, as when another device's operation moved the head. It compares about
// one root for each candidate between them, and at most the whole ring for one
// that is not retained.
func (e *Engine) readsTouched(reads *world.ReadSet, from, to *block.BlockRef) (touched, listed bool) {
	slot := e.pendingNext.Load()
	for range changeWatchHeads {
		// Stop at the World the reads came from.
		if to.EqualsRef(from) {
			return false, true
		}

		// Check the newest link not yet passed that leads here.
		var link *pendingChange
		if link, slot = e.pendingTo(to, slot); link == nil {
			return false, false
		}
		changes := link.changes.materialize()
		if changes.Unknown {
			return false, false
		}
		if reads.Touched(changes) {
			return true, true
		}
		to = link.base
	}
	return false, false
}

// pendingTo returns a retained candidate whose root is root and the slot below
// it, or nil. It searches the ring backwards from slot, where a candidate's
// predecessor is found first.
func (e *Engine) pendingTo(root *block.BlockRef, slot uint64) (*pendingChange, uint64) {
	for i := range uint64(changeWatchHeads) {
		at := slot - i
		if p := e.pendingChanges[at%changeWatchHeads].Load(); p != nil && p.root.EqualsRef(root) {
			return p, at - 1
		}
	}
	return nil, slot
}

// _ is a type assertion
var (
	_ world.Tx                       = (*forkedTx)(nil)
	_ world_block_tx.RecordableWorld = (*trackedFork)(nil)
)

// opWorld is every optional method an operation may ask its World for. A held
// write hands the operation a WorldState and a forked one a trackedFork, so
// both have each.
type opWorld interface {
	world.ObjectPurger
	world.ObjectBodyDecoder
	world.ObjectRootRefBatcher
	world.ConditionalObjectBodyBatcher

	// SetChangelogDisabled switches the changelog and reports a change.
	SetChangelogDisabled(ctx context.Context, disable bool) (bool, error)
}

// _ is a type assertion
var (
	_ opWorld = (*WorldState)(nil)
	_ opWorld = (*trackedFork)(nil)
)
