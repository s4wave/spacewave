package world_block

import (
	"context"
	"os"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	trace "github.com/s4wave/spacewave/db/traceutil"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	"github.com/s4wave/spacewave/net/peer"
)

// OptimisticWritesEnv set to "on" runs each leased write of an engine that
// records operations on a private fork, taking the writer slot only to commit.
// Any other value holds the slot from open to commit.
const OptimisticWritesEnv = "SPACEWAVE_WORLD_OPTIMISTIC_WRITES"

// errOptimisticConflict ends an optimistic write whose reads another commit
// changed, so its caller runs the write again on the newer World.
var errOptimisticConflict = errors.Wrap(world.ErrSuperseded, "another write changed what this write read")

// OptimisticStats counts the outcomes of an engine's optimistic writes.
type OptimisticStats struct {
	// Committed counts writes whose reads still held at commit.
	Committed atomic.Uint64
	// Touched counts writes refused because a commit changed their reads.
	Touched atomic.Uint64
	// Unproven counts writes refused because the changes since their fork
	// could not be listed.
	Unproven atomic.Uint64
}

// optimisticTx is a write that runs on a private fork of the published head
// without the writer slot, so its client's round trips keep no other writer
// waiting. Commit takes the slot, checks that no commit since the fork changed
// what the write read, and applies the recorded operations to the newest World.
//
// Invariant: a committed write read only values the World it commits onto
// still holds, so it is serializable at its commit. The check needs a change
// summary for every candidate from the turn's base back to the fork's root. A
// World root names its content, so a summary listing the changes from one root
// to the next is true of those roots whether or not the candidate it came from
// was accepted. A missing or unknown summary refuses the write.
type optimisticTx struct {
	// WorldState records each operation and applies it to the tracked fork.
	*world_block_tx.WorldState
	// engine commits the write.
	engine *Engine
	// tracked is the fork, recording its reads.
	tracked *trackedFork
	// base is the World root the fork started from.
	base *block.BlockRef
	// done is set once the write committed or was discarded.
	done atomic.Bool
}

// trackedFork is a write fork that records what is read through it, including
// the reads of the operations applied to it.
type trackedFork struct {
	world.TrackedWorldState
	// engine supplies the logger operations take.
	engine *Engine
	// fork holds the writes.
	fork *Tx
	// reads is what the write read.
	reads *world.ReadSet
	// author restores the author of the authenticated operations applied, for
	// their replay, or is nil.
	author func(context.Context) context.Context
	// sender sent the authenticated operations applied.
	sender peer.ID
}

// optimisticWrite reports whether a write opened with ctx runs on a fork.
func (e *Engine) optimisticWrite(ctx context.Context) bool {
	return e.recordOps && world.WriterLease(ctx) > 0 && !world.HeldWriter(ctx) && os.Getenv(OptimisticWritesEnv) == "on"
}

// newOptimisticTx opens a write on a private fork of the published head. The
// fork holds that head as a read snapshot does, so its blocks stay readable
// until the write ends.
func (e *Engine) newOptimisticTx(ctx context.Context) (*optimisticTx, error) {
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

	// Record operations above the read tracking.
	fork := NewTx(ws)
	reads := world.NewReadSet()
	tracked := &trackedFork{TrackedWorldState: reads.TrackWorldState(fork), engine: e, fork: fork, reads: reads}
	rec, err := world_block_tx.NewWorldState(ctx, tracked, true)
	if err != nil {
		fork.Discard()
		return nil, err
	}
	return &optimisticTx{WorldState: rec, engine: e, tracked: tracked, base: head.rootRef().Clone()}, nil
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

	// Apply it as WorldState.ApplyWorldOp does.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sysErr, err := op.ApplyWorldOp(ctx, t.engine.le, world.GuardOpWorldState(ctx, t), sender)
	if sysErr, err = world.GuardOpResult(ctx, sysErr, err); err != nil {
		return 0, sysErr, err
	}
	seqno, err := t.fork.GetSeqno(ctx)
	return seqno, err != nil, err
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
func (t *optimisticTx) Commit(ctx context.Context) error {
	// Trace the commit and take the write.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/optimistic-tx/commit")
	defer task.End()
	if t.done.Swap(true) {
		return tx.ErrDiscarded
	}
	defer t.tracked.fork.Discard()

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
	payloads, err := t.tracked.fork.state.takeReachable(ctx, recorded...)
	if err != nil {
		return err
	}
	defer payloads.Complete(nil)

	// Take the writer slot at the newest World. The slot is not leased: no
	// client drives it.
	etx, err := t.engine.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		return err
	}
	if err := t.replay(ctx, etx, batch, payloads, recorded); err != nil {
		etx.Discard()
		return err
	}
	return etx.Commit(ctx)
}

// replay checks the write's reads against the World etx builds on, then
// applies the recorded operations to it.
func (t *optimisticTx) replay(ctx context.Context, etx *EngineTx, batch *world_block_tx.TxBatch, payloads *block.PendingBatch, recorded []*block.BlockRef) error {
	// Check the reads against every candidate since the fork.
	stats := &t.engine.optimistic
	switch touched, proven := t.engine.readsTouched(t.tracked.reads, t.base, etx.baseHeadRef.GetRootRef()); {
	case !proven:
		stats.Unproven.Add(1)
		return errOptimisticConflict
	case touched:
		stats.Touched.Add(1)
		return errOptimisticConflict
	}

	// Encode the batch as recordedTx does.
	batch.ClearBucketID(etx.baseHeadRef.GetBucketId())
	op, err := world_block_tx.NewTxBatch(batch)
	if err != nil {
		return err
	}
	if etx.operation, err = op.MarshalVT(); err != nil {
		return err
	}
	etx.recordedRoots, etx.forkDrained = recorded, payloads.Drained

	// Hand over the payloads and apply the operations as their author.
	if _, err := etx.writeTx.state.ownedStore.PutBlockBatch(ctx, payloads.Entries); err != nil {
		return err
	}
	if t.tracked.author != nil {
		ctx = t.tracked.author(ctx)
	}
	if _, err := (&world_block_tx.TxBatch{Txs: batch.GetTxs()}).ExecuteTx(ctx, t.tracked.sender, t.engine.lookupOp, etx); err != nil {
		return errors.Wrap(err, "replay optimistic write")
	}
	stats.Committed.Add(1)
	return nil
}

// DeleteGraphObject refuses: the recorder applies the deletion without
// recording it, so applying the recorded operations would drop it.
func (t *optimisticTx) DeleteGraphObject(context.Context, string) error {
	return errors.New("an optimistic write cannot delete a graph object outside an operation")
}

// Discard drops the write.
func (t *optimisticTx) Discard() {
	if t.done.Swap(true) {
		return
	}
	t.WorldState.Discard()
	t.tracked.fork.Discard()
}

// readsTouched reports whether a candidate between the World roots from and to
// changed what reads holds. proven is false when a candidate's changes are not
// retained, as when another device's operation moved the head.
func (e *Engine) readsTouched(reads *world.ReadSet, from, to *block.BlockRef) (touched, proven bool) {
	for range changeWatchHeads {
		if to.EqualsRef(from) {
			return false, true
		}
		link := e.pendingTo(to)
		if link == nil {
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

// pendingTo returns a retained candidate whose root is root, or nil.
func (e *Engine) pendingTo(root *block.BlockRef) *pendingChange {
	for i := range e.pendingChanges {
		if p := e.pendingChanges[i].Load(); p != nil && p.root.EqualsRef(root) {
			return p
		}
	}
	return nil
}

// OptimisticStats returns the counts of the engine's optimistic writes.
func (e *Engine) OptimisticStats() *OptimisticStats { return &e.optimistic }

// _ is a type assertion
var (
	_ world.Tx                       = (*optimisticTx)(nil)
	_ world_block_tx.RecordableWorld = (*trackedFork)(nil)
)
