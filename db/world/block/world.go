package world_block

import (
	"context"
	"errors"
	fmt "fmt"
	"os"
	"sync"
	"sync/atomic"

	trace "github.com/s4wave/spacewave/db/traceutil"

	"github.com/aperturerobotics/cayley"
	"github.com/aperturerobotics/cayley/graph"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	kvtx_block_okra "github.com/s4wave/spacewave/db/kvtx/block/okra"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	kvtx_deferred "github.com/s4wave/spacewave/db/kvtx/deferred"
	kvtx_vlogger "github.com/s4wave/spacewave/db/kvtx/vlogger"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// objectKeyPrefix is the prefix used for object keys in storage.
var objectKeyPrefix = "o/"

// WorldState implements world state backed by a block graph.
// Note: GetRoot, WaitSeqno are concurrency safe.
// Note: all other calls are not concurrency safe. Callers use Tx for a mutex.
type WorldState struct {
	le        *logrus.Entry
	btx       *block.Transaction
	bcs       *block.Cursor
	write     bool
	verbose   bool
	discarded atomic.Bool
	// ended is the error a discarded state reports when the engine that
	// served it ended it, such as a retired engine's. When ended is unset,
	// the state reports tx.ErrDiscarded.
	ended atomic.Pointer[error]
	// readRelease ends the holds that keep the state's blocks readable, or
	// is nil. Discard runs it once.
	readRelease func()
	// base is the root the block state was loaded from. Writes prove their
	// root complete only when base is.
	base *block.BlockRef

	// store is the block store the World writes through. The volume behind it
	// owns physical reachability.
	store block.StoreOps
	// ownedStore is the write buffer this state created, nil for forks that
	// share their parent's. It records the blocks it writes, and Discard
	// releases those the final root does not reach.
	ownedStore *block.BufferedStore

	objTree kvtx.BlockTx
	// writeErr is the error of a write that stopped after changing part of
	// the state, such as a graph batch whose first deltas reached the buffer.
	// Once set, the state refuses to commit, so its owner discards it.
	writeErr error
	// format and graphSettings are the loaded root's format and graph
	// settings, which the graph tree opens with.
	format        WorldFormat
	graphSettings *GraphSettings
	// graphMtx guards opening the graph tree, which readers sharing a Tx's
	// read lock may race to. graphTree, graphOps and graphHd are nil until
	// the first graph access since the block state loaded, so an open or a
	// commit that never touches the graph reads none of it.
	graphMtx  sync.Mutex
	graphTree kvtx.BlockTx
	// graphOps holds the graph writes until Commit or Fork applies them to
	// graphTree in one batch.
	graphOps *kvtx_deferred.Ops
	graphHd  *cayley.Handle

	storage  world.WorldStorage
	lookupOp world.LookupOp
	// budget is the WriteBudget of the engine write this state serves, nil
	// otherwise. The state holds it because every operation of the write,
	// including a nested one a plugin applies over RPC with a context of its
	// own, is applied to this state, its objects or a Fork, which copies it.
	// ApplyWorldOp and ApplyObjectOp put it on the operation's context, so
	// the nested operation spends the budget of the write holding the writer.
	budget *world.WriteBudget
	// localBucketID marks same-bucket object roots as local DAG edges.
	localBucketID string

	// objectExistsMemo remembers object keys known to exist during the current
	// transaction so repeated HasObject calls skip redundant object-tree reads.
	// Reset whenever the transaction rebuilds its block state
	// (SetBlockTransaction, Discard). Not guarded by its own lock: the world
	// state is single-threaded per its contract and callers serialize through
	// Tx.
	objectExistsMemo map[string]struct{}

	pendingChanges []*block.Cursor // *WorldChange
	// pendingEntries is how many seqnos the flush of pendingChanges adds: one
	// per change with the changelog off, and one per run of changes of one
	// type with it on, since the flush batches each run into one entry.
	pendingEntries uint64
	// pendingType is the type of the last pending change.
	pendingType WorldChangeType
	// typeDeltas holds, per type ID, the type edges the pending changes add
	// less those they remove. The flush of pendingChanges adds them to the
	// root's type counts.
	typeDeltas map[string]int64
	// modObjects holds the record cursors of each object written since the
	// last Commit, which stamps them with the seqno it reaches. The last
	// cursor of a key holds the record in the tree. Earlier cursors back
	// changelog entries.
	modObjects map[string][]*block.Cursor
	// setRoots maps each object key whose root was set since the last take,
	// Commit or Discard to its final same-bucket root. See noteSetRoot.
	setRoots map[string]*block.BlockRef
	// loggedRoots holds each same-bucket root a changelog entry written
	// since the last take, Commit or Discard links on its new side. See
	// noteLoggedRoot.
	loggedRoots []*block.BlockRef
	// changeKeys holds the object keys touched by queueWorldChange since the
	// last take, Commit, Discard, or SetBlockTransaction.
	changeKeys map[string]struct{}
	// changeQuads holds the graph quads touched by queueWorldChange since the
	// last take, Commit, Discard, or SetBlockTransaction, spelled as the graph
	// stores them.
	changeQuads map[quadKey]struct{}
	// changeUnknown names why the pending changes cannot be listed, empty
	// while they can: they exceeded changeDiffLimit or held an unspellable
	// quad.
	changeUnknown world.UnknownCause

	// seqnoBcast guards the fields below.
	seqnoBcast broadcast.Broadcast
	// seqno is the current sequence number of the world state: the changelog
	// position its pending changes reach once flushed. A run of same-type
	// changes shares one seqno, so it does not move on every change.
	seqno uint64

	// revs wakes the waiters of an object when a change references its key.
	revs revWatch
}

// worldStateHolds is what a WorldState owns beyond its blocks, given at
// construction so no reader sees a state without it.
type worldStateHolds struct {
	// release ends the holds that keep the state's blocks readable, or is
	// nil. The state runs it on Discard, and the constructor on failure.
	release func()
	// localBucketID marks same-bucket object roots as local DAG edges.
	localBucketID string
	// budget is the WriteBudget of the engine write the state serves, or nil.
	budget *world.WriteBudget
	// buffer is the write buffer the state owns, or nil.
	buffer *block.BufferedStore
}

// NewWorldState constructs a new world handle.
// btx can be nil to not write during Commit()
// bcs is located at the root of the world (the World block).
// if bcs is empty, creates a new empty world.
// store is the block store the World writes through.
// if verbose is true, verbose logging of the graph key/value is enabled.
func NewWorldState(
	ctx context.Context,
	le *logrus.Entry,
	write bool,
	btx *block.Transaction,
	bcs *block.Cursor,
	store block.StoreOps,
	storage world.WorldStorage,
	lookupOp world.LookupOp,
	verbose bool,
) (*WorldState, error) {
	return newWorldStateHolding(ctx, le, write, btx, bcs, store, storage, lookupOp, verbose, worldStateHolds{})
}

// newWorldStateHolding constructs a world handle as NewWorldState does that
// owns holds from the start, releasing them if construction fails.
func newWorldStateHolding(
	ctx context.Context,
	le *logrus.Entry,
	write bool,
	btx *block.Transaction,
	bcs *block.Cursor,
	store block.StoreOps,
	storage world.WorldStorage,
	lookupOp world.LookupOp,
	verbose bool,
	holds worldStateHolds,
) (*WorldState, error) {
	// Start the World-state trace.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/world-state/new")
	defer task.End()

	// Build the World state and load it from the block transaction.
	_, subtask := trace.NewTask(ctx, "hydra/world-block/world-state/new/init-struct")
	tx := &WorldState{
		btx:     btx,
		bcs:     bcs,
		le:      le,
		write:   write,
		verbose: verbose,
		store:   store,

		storage:  storage,
		lookupOp: lookupOp,

		readRelease:   holds.release,
		localBucketID: holds.localBucketID,
		budget:        holds.budget,
		ownedStore:    holds.buffer,
	}
	subtask.End()
	taskCtx, subtask := trace.NewTask(ctx, "hydra/world-block/world-state/new/set-block-transaction")
	err := tx.SetBlockTransaction(taskCtx, btx, bcs)
	subtask.End()
	if err != nil {
		if holds.release != nil {
			holds.release()
		}
		return nil, err
	}
	return tx, nil
}

// BuildWorldStateFromCursor builds a world state from a bucket lookup cursor.
func BuildWorldStateFromCursor(
	ctx context.Context,
	le *logrus.Entry,
	write bool,
	bls *bucket_lookup.Cursor,
	storage world.WorldStorage,
	lookupOp world.LookupOp,
	verbose bool,
) (*WorldState, error) {
	// Pin the cursor's root for the life of the state through the cursor's
	// block store, which may keep a staged root in memory that the raw bucket
	// lacks.
	store := bls.GetBlockStore()
	btx, bcs := bls.BuildTransaction(nil)
	releaseRoot, err := block.PinRoot(ctx, store, bls.GetRef().GetRootRef())
	if err != nil {
		return nil, err
	}

	// Build the state, which releases the pin on Discard and keeps objects in
	// the cursor's bucket as local edges of the World DAG.
	return newWorldStateHolding(ctx, le, write, btx, bcs, store, storage, lookupOp, verbose, worldStateHolds{
		release:       releaseRoot,
		localBucketID: bls.GetRefWithOpArgs().GetBucketId(),
	})
}

// GetReadOnly returns if the world handle is read-only.
func (t *WorldState) GetReadOnly() bool {
	return !t.write
}

// Sync fences the block writes made through this state durable.
// A bare world state fences only its block store. The durable head is advanced
// by the owning Engine (see Engine.Sync). Returns (true, nil) when there is no
// store to fence (read-only or coordinator-backed states).
func (t *WorldState) Sync(ctx context.Context) (bool, error) {
	if t.store == nil {
		return true, nil
	}
	fenced, err := t.store.Sync(ctx)
	if err == nil && fenced && t.write {
		err = block.MarkDerivedRootsComplete(ctx, t.store, t.base, t.GetRootRef())
	}
	return fenced, err
}

// Flush writes the block writes made through this state to the backing store
// without its durability fence, then records the root's completion proof. The
// caller guarantees that a later durable commit makes both durable in order
// (see volume.WriteOrderer). States without a buffered store have nothing to
// write.
func (t *WorldState) Flush(ctx context.Context) error {
	// Write the buffered blocks.
	store, ok := t.store.(*block.BufferedStore)
	if !ok {
		return nil
	}
	if err := store.Flush(ctx); err != nil {
		return err
	}

	// Record the written root's completion proof.
	if t.write {
		return block.MarkDerivedRootsComplete(ctx, t.store, t.base, t.GetRootRef())
	}
	return nil
}

// TakePending borrows the block writes buffered by this state, so an atomic
// publication can write them in place of Flush. The caller completes the batch
// with the publication's result. A failed batch returns to the buffer. A state
// without a write buffer returns an empty batch.
func (t *WorldState) TakePending(ctx context.Context) (*block.PendingBatch, error) {
	if t.ownedStore == nil {
		return &block.PendingBatch{}, nil
	}
	return t.ownedStore.TakePending(ctx)
}

// takeReachable borrows from the write buffer the blocks roots reach,
// children before parents, as TakePending does for every buffered block. The
// state must own a write buffer.
func (t *WorldState) takeReachable(ctx context.Context, roots ...*block.BlockRef) (*block.PendingBatch, error) {
	return t.ownedStore.TakeReachable(ctx, roots...)
}

// objectWake returns the wait for the next change referencing key. The caller
// ends it with waitRev, or with Leave when it does not wait.
func (t *WorldState) objectWake(key string) *revWait {
	return t.revs.wait(key)
}

// SetBufferedStoreSettings overrides the BufferedStore settings used by the
// underlying block Transaction during Commit. Pass nil to reset to defaults.
// No-op if the world state has no write transaction.
func (t *WorldState) SetBufferedStoreSettings(s *block.BufferedStoreSettings) {
	if t == nil || t.btx == nil {
		return
	}
	t.btx.SetBufferedStoreSettings(s)
}

// GetRootRef returns the current root reference.
func (t *WorldState) GetRootRef() *block.BlockRef {
	return t.bcs.GetRef()
}

// GetBcs returns the root block cursor.
func (t *WorldState) GetBcs() *block.Cursor {
	return t.bcs
}

// GetRoot builds the Root object from the block cursor.
//
// Concurrency safe.
func (t *WorldState) GetRoot(ctx context.Context) (*World, error) {
	// bcs uses mutexes internally so GetRoot is concurrency safe.
	return UnmarshalWorld(ctx, t.bcs)
}

// GetSeqno returns the current seqno of the world state.
// This is also the sequence number of the most recent change.
// Initializes at 0 for initial world state.
func (t *WorldState) GetSeqno(ctx context.Context) (uint64, error) {
	var currSeqno uint64
	t.seqnoBcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		currSeqno = t.seqno
	})
	return currSeqno, nil
}

// WaitSeqno waits for the seqno of the world state to be >= value.
// Returns the seqno when the condition is reached.
// If value == 0, this might return immediately unconditionally.
func (t *WorldState) WaitSeqno(ctx context.Context, value uint64) (uint64, error) {
	for {
		var waitCh <-chan struct{}
		var err error
		var seqno uint64
		t.seqnoBcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			if derr := t.discardErr(); derr != nil {
				err = derr
				return
			}

			seqno = t.seqno
			if seqno >= value {
				return
			}

			waitCh = getWaitCh()
		})
		if err != nil {
			return 0, err
		}
		if waitCh == nil {
			return seqno, nil
		}

		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-waitCh:
		}
	}
}

// waitRev waits until woken fires, then leaves it. The caller takes woken from
// revs before reading the object. waitRev reports why the state ended once the
// state is discarded, as WaitSeqno does.
func (t *WorldState) waitRev(ctx context.Context, woken *revWait) error {
	defer woken.Leave()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-woken.Woken:
		return t.discardErr()
	}
}

// BuildStorageCursor builds a cursor to the world storage with an empty ref.
// The cursor should be released independently of the WorldState.
// Be sure to call Release on the cursor when done.
func (t *WorldState) BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error) {
	// Build a storage cursor and attach the transaction store.
	storage := t.storage
	if storage == nil {
		return nil, world.ErrWorldStorageUnavailable
	}
	cursor, err := storage.BuildStorageCursor(ctx)
	if err != nil {
		return nil, err
	}
	t.setCursorStore(ctx, cursor)
	return cursor, nil
}

// StageWorldState returns a stage over this write state's storage.
func (t *WorldState) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	if !t.write {
		return nil, tx.ErrNotWrite
	}
	return world.NewTransactionStage(t), nil
}

// setCursorStore routes the cursor's blocks through the transaction store, and
// records the pages its transactions replace into the World's log, if any. A
// read-only state's cursor rejects writes.
func (t *WorldState) setCursorStore(ctx context.Context, cursor *bucket_lookup.Cursor) {
	if t.store != nil {
		cursor.SetTransactionStore(t.store)
	}
	if !t.write {
		setReadOnlyCursor(ctx, cursor)
	}
}

// AccessWorldState builds a bucket lookup cursor with an optional ref.
// If the ref is empty, returns empty cursor in the same bucket + volume as the world.
// The lookup cursor will be released after cb returns.
func (t *WorldState) AccessWorldState(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	storage := t.storage
	if storage == nil {
		return world.ErrWorldStorageUnavailable
	}
	return storage.AccessWorldState(ctx, ref, func(cursor *bucket_lookup.Cursor) error {
		t.setCursorStore(ctx, cursor)
		return cb(cursor)
	})
}

// ApplyWorldOp applies a batch operation at the world level.
// The handling of the operation is operation-type specific.
// Returns the seqno following the operation execution.
// If nil is returned for the error, implies success.
func (t *WorldState) ApplyWorldOp(
	rctx context.Context,
	op world.Operation,
	opSender peer.ID,
) (uint64, bool, error) {
	// Reject an empty or discarded operation.
	if op == nil {
		return 0, false, world.ErrEmptyOp
	}
	if err := t.discardErr(); err != nil {
		return 0, false, err
	}

	// Validate the world operation.
	if err := world.ValidateOp(op); err != nil {
		return 0, false, err
	}

	// Cancel the apply context when the operation returns.
	ctx, subCtxCancel := context.WithCancel(rctx)
	defer subCtxCancel()

	// Apply the world operation within the write's budget, through a handle
	// that carries the guards of the guarded states the op came through, and
	// fail it with any guard error its tree recorded, so no commit keeps it.
	ctx = world.WithWriteBudget(ctx, t.budget)
	sysErr, err := op.ApplyWorldOp(ctx, t.le, world.GuardOpWorldState(ctx, t), opSender)
	sysErr, err = world.GuardOpResult(ctx, sysErr, err)
	if err != nil {
		return 0, sysErr, err
	}

	// Read the sequence number after the operation.
	seq, err := t.GetSeqno(ctx)
	if err != nil {
		return 0, true, err
	}
	return seq, false, nil
}

// Fork forks the current world state into a completely separate world state.
//
// Creates a new block transaction.
func (t *WorldState) Fork(ctx context.Context) (world.WorldState, error) {
	// A discarded state, or one holding a partial write, cannot fork.
	if err := t.wholeErr(); err != nil {
		return nil, err
	}

	// Apply the held graph and object writes, then detach a copy of the World
	// root the fork owns.
	if err := t.flushGraphWrites(ctx); err != nil {
		return nil, err
	}
	if err := t.flushObjectWrites(ctx); err != nil {
		return nil, err
	}
	bcs := t.bcs.DetachTransaction()
	if err := t.forkStagedWrites(ctx, bcs); err != nil {
		return nil, err
	}
	blk, _ := bcs.GetBlock()
	var blkv *World
	if blk != nil {
		var ok bool
		blkv, ok = blk.(*World)
		if !ok {
			return nil, block.ErrUnexpectedType
		}
	}
	if blkv != nil {
		blkv = blkv.CloneVT()
		bcs.SetBlock(blkv, false)
	} else {
		blkv = &World{}
		bcs.SetBlock(blkv, true)
	}

	// Pin the root and build the fork on it.
	release, err := block.PinRoot(ctx, t.store, t.GetRootRef())
	if err != nil {
		return nil, err
	}
	return newWorldStateHolding(
		ctx,
		t.le,
		t.write,
		bcs.GetTransaction(),
		bcs,
		t.store,
		t.storage,
		t.lookupOp,
		t.verbose,
		worldStateHolds{release: release, localBucketID: t.localBucketID, budget: t.budget},
	)
}

// forkStagedWrites gives the transaction of bcs, a cursor detached from the
// state's root, a staging store of its own that holds a copy of the blocks
// the state staged and has not published. A detached cursor otherwise reads
// and stages through the state's staging store, so the fork's commit would
// leave its pages there and write a root to the fork's store that references
// pages the store lacks. With its own staging store the commit publishes
// every staged page the root references into the store the root is written
// to, whatever the state does with its own staged blocks afterwards.
func (t *WorldState) forkStagedWrites(ctx context.Context, bcs *block.Cursor) error {
	// A state that staged nothing has nothing the fork lacks.
	staged := t.btx.GetStagedStore()
	if staged == nil {
		return nil
	}

	// Copy the staged blocks into a staging store over the fork's own store.
	forkTx := bcs.GetTransaction()
	forkStaged := forkTx.StageWrites(ctx, forkTx.GetStoreOps())
	if err := staged.CopyPendingTo(ctx, forkStaged); err != nil {
		return err
	}

	// Read the fork through its own staging store instead of the state's.
	if store, _ := bcs.GetBlockStore(); store == block.StoreOps(staged) {
		bcs.SetBlockStore(nil)
	}
	return nil
}

// SetBlockTransaction loads the state from the given block transaction and cursor.
func (t *WorldState) SetBlockTransaction(ctx context.Context, btx *block.Transaction, bcs *block.Cursor) error {
	return t.setBlockTransaction(ctx, btx, bcs)
}

// setBlockTransaction rebuilds the world state onto btx and bcs.
func (t *WorldState) setBlockTransaction(
	ctx context.Context,
	btx *block.Transaction,
	bcs *block.Cursor,
) error {
	// Start the block-transaction trace.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/world-state/set-block-transaction")
	defer task.End()

	// Unmarshal the World root.
	taskCtx, subtask := trace.NewTask(ctx, "hydra/world-block/world-state/set-block-transaction/unmarshal-root")
	root, err := block.UnmarshalBlock[World](taskCtx, bcs)
	subtask.End()
	if err != nil {
		return err
	}
	if err := root.checkTreeImpls(); err != nil {
		return err
	}

	// Build the object tree.
	taskCtx, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/set-block-transaction/build-object-tree")
	objTree, err := t.buildObjectTree(taskCtx, bcs)
	subtask.End()
	if err != nil {
		return err
	}

	// Swap in the rebuilt object tree and drop the graph tree, which opens on
	// its next use, and the object memo.
	_, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/set-block-transaction/swap-handles")
	t.btx, t.bcs, t.base = btx, bcs, bcs.GetRef().Clone()
	if t.graphHd != nil {
		_ = t.graphHd.Close()
	}
	if t.graphTree != nil {
		t.graphTree.Discard()
	}
	if t.objTree != nil {
		t.objTree.Discard()
	}
	t.objTree, t.format, t.graphSettings = objTree, root.GetFormat(), root.GetGraphSettings()
	t.graphTree, t.graphOps, t.graphHd = nil, nil, nil

	// The rebuilt block state supersedes any transaction-local object memo.
	t.objectExistsMemo = nil
	t.modObjects = nil
	t.setRoots = nil
	t.loggedRoots = nil
	t.resetChanges()
	subtask.End()

	// Update the sequence number from the new root and wake every object
	// waiter, since any object may differ at it.
	_, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/set-block-transaction/update-seqno")
	t.updateSeqno(root)
	t.revs.wakeAll()
	subtask.End()
	return nil
}

// wholeErr is discardErr, or ErrPartialWrite once a write stopped after
// changing part of the state, for the calls that carry the state forward:
// commit and fork.
func (t *WorldState) wholeErr() error {
	if err := t.discardErr(); err != nil {
		return err
	}
	if t.writeErr != nil {
		return fmt.Errorf("%w: %w", ErrPartialWrite, t.writeErr)
	}
	return nil
}

// failWrite records err, from a write that may have changed part of the
// state, so the state refuses to commit, and returns it.
func (t *WorldState) failWrite(err error) error {
	if err != nil && t.writeErr == nil {
		t.writeErr = err
	}
	return err
}

// failGraphCall is failWrite for the error of one graph call, which leaves
// the graph unchanged when it rejected a delta: the call checks every delta
// before it writes.
func (t *WorldState) failGraphCall(err error) error {
	if _, ok := errors.AsType[*graph.DeltaError](err); ok {
		return err
	}
	return t.failWrite(err)
}

// discardErr returns nil while the state is not discarded, and otherwise the
// error its operations report: why the engine ended it, or tx.ErrDiscarded.
func (t *WorldState) discardErr() error {
	if !t.discarded.Load() {
		return nil
	}
	if err := t.ended.Load(); err != nil {
		return *err
	}
	return tx.ErrDiscarded
}

// end records err as the error the state's operations report once it is
// discarded. The engine that serves the state calls it before it discards
// the state.
func (t *WorldState) end(err error) {
	t.ended.Store(&err)
}

// Discard discards the resources in the WorldState.
func (t *WorldState) Discard() {
	// Discard only once.
	if t.discarded.Swap(true) {
		return
	}

	// Drop the trees, the unpublished staged writes and the read memo.
	if t.objTree != nil {
		t.objTree.Discard()
	}
	if t.graphTree != nil {
		t.graphTree.Discard()
	}
	t.btx.DiscardStagedWrites()
	t.bcs.GetTransaction().DropReadMemo()

	// Release the written blocks the final root does not reach.
	if t.ownedStore != nil {
		if err := t.ownedStore.ReleaseUnreached(context.Background(), t.GetRootRef()); err != nil {
			t.le.WithError(err).Warn("unable to release unreached world blocks")
		}
	}

	// Release the base root pin and wake the sequence and object waiters.
	if t.readRelease != nil {
		t.readRelease()
		t.readRelease = nil
	}
	t.objectExistsMemo = nil
	t.modObjects = nil
	t.setRoots = nil
	t.loggedRoots = nil
	t.resetChanges()
	t.seqnoBcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		broadcast()
	})
	t.revs.close()
}

// PrepareCommit folds the pending changes into the World tree: it applies the
// held graph writes, records the world changes in the log and stamps the
// written objects. It reads every tree page the commit rewrites and writes no
// block. Commit runs it first. A fork that prepared leaves the pages it read
// in the block cache, so the Commit of a write on the same World finds them
// in memory.
func (t *WorldState) PrepareCommit(ctx context.Context) error {
	// Prepare needs a live write state.
	if !t.write {
		return tx.ErrNotWrite
	}
	if err := t.wholeErr(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return context.Canceled
	}

	// Load the World root the pending changes apply to.
	taskCtx, subtask := trace.NewTask(ctx, "hydra/world-block/world-state/commit/get-root")
	w, err := t.GetRoot(taskCtx)
	subtask.End()
	if err != nil {
		return err
	}

	// Apply the held graph writes to the graph tree.
	taskCtx, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/commit/flush-graph-writes")
	err = t.flushGraphWrites(taskCtx)
	subtask.End()
	if err != nil {
		return fmt.Errorf("graph write flush: %w", err)
	}

	// Record the pending changes in the World root.
	taskCtx, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/commit/flush-world-changes")
	err = t.flushWorldChanges(taskCtx, w)
	subtask.End()
	if err != nil {
		return fmt.Errorf("world change log: %w", err)
	}

	// Stamp the written objects with the seqno this commit reaches.
	taskCtx, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/commit/stamp-mod-seqno")
	err = t.stampModSeqno(taskCtx, w.GetLastChange().GetSeqno())
	subtask.End()
	if err != nil {
		return fmt.Errorf("object mod seqno: %w", err)
	}

	// Apply the held object writes, the stamps included, as one batch.
	taskCtx, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/commit/flush-object-writes")
	err = t.flushObjectWrites(taskCtx)
	subtask.End()
	if err != nil {
		return fmt.Errorf("object write flush: %w", err)
	}
	return nil
}

// Commit commits the current pending changes to the block cursor and updates
// the WorldState with the new root.
func (t *WorldState) Commit(ctx context.Context) error {
	// Trace the commit.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/world-state/commit")
	defer task.End()

	// Fold the pending changes into the World tree.
	if err := t.PrepareCommit(ctx); err != nil {
		return err
	}
	if t.btx == nil {
		t.modObjects = nil
		t.setRoots = nil
		t.loggedRoots = nil
		t.resetChanges()
		return nil
	}

	// Write the dirty blocks and release the tree data. Write batches the
	// volume's reference updates into one flush.
	taskCtx, subtask := trace.NewTask(ctx, "hydra/world-block/world-state/commit/block-write")
	_, bcs, err := t.btx.Write(taskCtx, true)
	subtask.End()
	if err != nil {
		return fmt.Errorf("world block write: %w", err)
	}

	// Rebuild the state on the written root.
	taskCtx, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/commit/set-block-transaction")
	err = t.setBlockTransaction(taskCtx, t.btx, bcs)
	subtask.End()
	if err != nil {
		return fmt.Errorf("world state rebuild: %w", err)
	}

	return nil
}

// buildObjectTree builds the object tree handle.
func (t *WorldState) buildObjectTree(ctx context.Context, bcs *block.Cursor) (kvtx.BlockTx, error) {
	// Open the object tree on the World's object key-value store.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/world-state/build-object-tree")
	defer task.End()
	tree, err := kvtx_block.BuildKvTransaction(ctx, bcs.FollowSubBlock(1), t.write)
	if err != nil {
		return nil, err
	}

	// Hold a write's okra object writes until the commit when the switch is on.
	if packed, ok := tree.(*kvtx_block_okra.Tx); ok && t.write && objectWritesHeld {
		packed.DeferCursorWrites()
	}
	return tree, nil
}

// ObjectWritesEnv identifies the environment variable that, set to "on", makes
// a write's object tree hold its object writes until the commit instead of
// applying each at once. It is off by default.
const ObjectWritesEnv = "SPACEWAVE_WORLD_HELD_OBJECT_WRITES"

// objectWritesHeld is read once at startup from ObjectWritesEnv.
var objectWritesHeld = os.Getenv(ObjectWritesEnv) == "on"

// heldTree is a tree that holds writes until Flush applies them to its root:
// an Okra tree holding its cursor writes, and a page tree, which holds every
// write.
type heldTree interface {
	// Flush applies the held writes to the tree's root.
	Flush(ctx context.Context) error
}

// flushTree applies the writes tree holds, if it is a tree that holds any.
func flushTree(ctx context.Context, tree kvtx.BlockTx) error {
	if held, ok := tree.(heldTree); ok {
		return held.Flush(ctx)
	}
	return nil
}

// replacesRecords reports whether the object tree stores a record's reference
// in a page it builds anew, so a record changed through its cursor reaches
// the tree only when it is set at its key again. An IAVL tree follows the
// cursor instead.
func replacesRecords(tree kvtx.BlockTx) bool {
	switch tree.(type) {
	case *kvtx_block_okra.Tx, *kvtx_block_pagetree.Tx:
		return true
	}
	return false
}

// flushObjectWrites applies the object writes the object tree holds. A write
// holds them so a commit rebuilds each tree page it changes once, rather than
// once per object write. See kvtx_block_okra.Tx.DeferCursorWrites and
// kvtx_block_pagetree.Tx.Flush.
func (t *WorldState) flushObjectWrites(ctx context.Context) error {
	return flushTree(ctx, t.objTree)
}

// flushGraphWrites applies the held graph writes to the graph tree, and the
// writes a page tree holds to its root.
func (t *WorldState) flushGraphWrites(ctx context.Context) error {
	// Hand the held graph writes to the tree.
	if t.graphOps != nil {
		if err := t.graphOps.Flush(ctx); err != nil {
			return err
		}
	}

	// Apply the writes the tree itself holds.
	if t.graphTree == nil {
		return nil
	}
	return flushTree(ctx, t.graphTree)
}

// graph returns the graph handle, opening the graph tree on its first use
// since the block state loaded. The tree's reads run on a context that is
// never canceled, since the handle keeps it for its internal transactions.
func (t *WorldState) graph(ctx context.Context) (*cayley.Handle, error) {
	t.graphMtx.Lock()
	defer t.graphMtx.Unlock()
	if t.graphHd == nil {
		tree, ops, hd, err := t.buildGraphTree(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		t.graphTree, t.graphOps, t.graphHd = tree, ops, hd
	}
	return t.graphHd, nil
}

// graphKvTx returns the graph tree's key-value transaction, opening the tree on
// its first use.
func (t *WorldState) graphKvTx(ctx context.Context) (kvtx.BlockTx, error) {
	if _, err := t.graph(ctx); err != nil {
		return nil, err
	}
	return t.graphTree, nil
}

// buildGraphTree opens the loaded root's graph tree and its graph handle.
//
// The handle writes through deferred ops that hold the writes of many cayley
// transactions, so a World transaction rehashes the graph tree once per
// commit instead of once per graph write.
func (t *WorldState) buildGraphTree(ctx context.Context) (kvtx.BlockTx, *kvtx_deferred.Ops, *cayley.Handle, error) {
	// Start the graph-tree trace.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/world-state/build-graph-tree")
	defer task.End()

	// Build the graph key-value transaction.
	taskCtx, subtask := trace.NewTask(ctx, "hydra/world-block/world-state/build-graph-tree/build-kv-transaction")
	ktx, err := kvtx_block.BuildKvTransaction(taskCtx, t.bcs.FollowSubBlock(2), t.write)
	subtask.End()
	if err != nil {
		return nil, nil, nil, err
	}

	// Wrap the graph transaction in a verbose logger when requested.
	if t.verbose {
		ktx = kvtx_vlogger.NewBlockTx(t.le, ktx)
	}

	// Open the graph in the root's format and under its settings.
	// NOTE: the ctx is used here for internal hidalgo k/v transactions!
	// ctx must not be canceled while WorldState is in use!
	taskCtx, subtask = trace.NewTask(ctx, "hydra/world-block/world-state/build-graph-tree/new-graph-handle")
	var graphOps *kvtx_deferred.Ops
	var graphStore kvtx.TxOps = ktx
	if batch, ok := ktx.(kvtx.WriteBatchTxOps); ok && t.write {
		graphOps = kvtx_deferred.NewOps(ktx, batch, 0, 0)
		graphStore = graphOps
	}
	graphHd, err := openGraph(taskCtx, t.format, t.graphSettings, graphStore)
	subtask.End()
	if err != nil {
		ktx.Discard()
		return nil, nil, nil, err
	}

	return ktx, graphOps, graphHd, nil
}

// _ is a type assertion
var (
	_ world.WorldState         = (*WorldState)(nil)
	_ world.ForkableWorldState = (*WorldState)(nil)
)
