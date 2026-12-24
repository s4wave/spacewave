package world_block_tx

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// WorldState implements a WorldState which tracks applied operations as a TxBatch.
type WorldState struct {
	// ctx is the world state context.
	ctx context.Context
	// world is the temporary write world
	world RecordableWorld
	// write indicates if the world state allows writes.
	write bool

	// mtx guards the fields below.
	mtx sync.Mutex
	// discarded indicates the state is discarded.
	discarded bool
	// txBatch is the batch of applied txs so far.
	txBatch *TxBatch
	// payloads are the payload roots of the payload operations txBatch
	// records. The entries carry those roots only inside the encoded
	// operations.
	payloads []*block.BlockRef
}

// RecordableWorld is a World state a recorder can apply operations to: the
// state reports the object roots each operation set, so the recorded entry
// references them. A World state that cannot report them cannot be recorded.
type RecordableWorld interface {
	world.WorldState

	// TakeSetRoots returns the same-bucket roots set since the last call that
	// the committed World can reach, and forgets them: the final root of each
	// object, then each root a changelog entry links on its new side.
	TakeSetRoots() []*block.BlockRef
}

// NewWorldState constructs a recorder over world without forking it.
func NewWorldState(ctx context.Context, world RecordableWorld, write bool) (*WorldState, error) {
	return &WorldState{
		ctx:     ctx,
		world:   world,
		write:   write,
		txBatch: &TxBatch{},
	}, nil
}

// GetReadOnly returns if the state is read-only.
func (w *WorldState) GetReadOnly() bool {
	return !w.write
}

// Sync fences the block writes made through the underlying world state durable.
func (w *WorldState) Sync(ctx context.Context) (bool, error) {
	return w.world.Sync(ctx)
}

// GetSeqno returns the current seqno of the world state.
// This is also the sequence number of the most recent change.
// Initializes at 0 for initial world state.
// Note: this will be an estimate ONLY of the final seqno.
func (w *WorldState) GetSeqno(ctx context.Context) (uint64, error) {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	return w.world.GetSeqno(ctx)
}

// GetObjectBodiesBatchPage reads one page of object bodies and the seqno from
// the wrapped state.
func (w *WorldState) GetObjectBodiesBatchPage(ctx context.Context, keys []string, byteBudget int) ([]*world.ObjectBody, uint32, uint64, error) {
	// Hold the WorldState lock while reading the page.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject page reads after the WorldState is discarded.
	if w.discarded {
		return nil, 0, 0, tx.ErrDiscarded
	}
	return w.world.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
}

// GetObjectBodiesBatchPageConditional reads one conditional page of object
// bodies and the seqno from the wrapped state.
func (w *WorldState) GetObjectBodiesBatchPageConditional(
	ctx context.Context,
	keys []string,
	known []world.ObjectBodyVersion,
	byteBudget int,
) ([]*world.ObjectBody, uint32, uint64, error) {
	// Hold the WorldState lock while reading the page.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject page reads after the WorldState is discarded.
	if w.discarded {
		return nil, 0, 0, tx.ErrDiscarded
	}
	return world.GetObjectBodiesBatchPageConditional(ctx, w.world, keys, known, byteBudget)
}

// DecodeObjectBodies decodes object bodies through the wrapped state.
func (w *WorldState) DecodeObjectBodies(ctx context.Context, keys []string, ctor func() block.Block) ([]*world.ObjectBody, bool, error) {
	// Hold the WorldState lock while decoding.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject reads after the WorldState is discarded.
	if w.discarded {
		return nil, false, tx.ErrDiscarded
	}
	return world.DecodeObjectBodies(ctx, w.world, keys, ctor)
}

// WaitSeqno waits for the seqno of the world state to be >= value.
// Returns the seqno when the condition is reached.
// If value == 0, this might return immediately unconditionally.
func (w *WorldState) WaitSeqno(ctx context.Context, value uint64) (uint64, error) {
	return w.world.WaitSeqno(ctx, value)
}

// WaitObjectRev waits through the World the operations apply to, without the
// recorder's lock, so the operations it waits on can apply.
func (w *WorldState) WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	return world.WaitObjectRev(ctx, w.world, key, rev, ignoreNotFound)
}

// WaitObjectRoot waits through the World the operations apply to, without the
// recorder's lock, so the operations it waits on can apply.
func (w *WorldState) WaitObjectRoot(ctx context.Context, seen *world.ObjectRootRef) error {
	return world.WaitObjectChange(ctx, w.world, seen)
}

// BuildStorageCursor builds a cursor to the world storage with an empty ref.
// The cursor should be released independently of the WorldState.
// Be sure to call Release on the cursor when done.
func (w *WorldState) BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error) {
	return w.world.BuildStorageCursor(ctx)
}

// StageWorldState returns a stage over the transaction's storage.
func (w *WorldState) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	if !w.write {
		return nil, tx.ErrNotWrite
	}
	return world.NewTransactionStage(w), nil
}

// AccessWorldState builds a bucket lookup cursor with an optional ref.
// If the ref is empty, returns empty cursor in the same bucket + volume as the world.
// The lookup cursor will be released after cb returns.
func (w *WorldState) AccessWorldState(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	return w.world.AccessWorldState(ctx, ref, cb)
}

// ApplyWorldOp applies a batch operation at the world level.
// The handling of the operation is operation-type specific.
// Returns the seqno following the operation execution.
// If nil is returned for the error, implies success.
func (w *WorldState) ApplyWorldOp(
	ctx context.Context,
	op world.Operation,
	opSender peer.ID,
) (uint64, bool, error) {
	// Reject a read transaction.
	if !w.write {
		return 0, false, tx.ErrNotWrite
	}

	// Build the batch entry that records the op.
	t, err := NewTxApplyWorldOp(op, opSender)
	if err != nil {
		return 0, false, err
	}

	// Hold the transaction open while the op applies.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if w.discarded {
		return 0, false, tx.ErrDiscarded
	}

	// Apply the op, then record it with the roots it set.
	w.takeSetRootsLocked()
	seqno, sysErr, err := w.world.ApplyWorldOp(ctx, op, opSender)
	if err == nil {
		t.GetTxApplyWorldOp().SetRoots = w.takeSetRootsLocked()
		w.recordLocked(t, op)
	}
	return seqno, sysErr, err
}

// GetObject looks up an object by key.
// Returns nil, false if not found.
func (w *WorldState) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	// Hold the WorldState lock while looking up the object.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject object access after the WorldState is discarded.
	if w.discarded {
		return nil, false, tx.ErrDiscarded
	}

	// Wrap the object handle for transaction recording and release failed lookups.
	objs, objsFound, err := w.world.GetObject(ctx, key)
	if err != nil || !objsFound {
		world.ReleaseObjectState(objs)
		return nil, false, err
	}
	return NewObjectState(w, key, objs), true, nil
}

// IterateObjects returns an iterator with the given object key prefix.
// The prefix is NOT clipped from the output keys.
// Keys are returned in sorted order.
// Must call Next() or Seek() before valid.
// Call Close when done with the iterator.
// Any init errors will be available via the iterator's Err() method.
func (w *WorldState) IterateObjects(ctx context.Context, prefix string, reversed bool) world.ObjectIterator {
	return NewObjectIterator(w, ctx, prefix, reversed)
}

// CreateObject creates a object with a key and initial root ref.
func (w *WorldState) CreateObject(ctx context.Context, key string, rootRef *bucket.ObjectRef) (world.ObjectState, error) {
	// Require a writable WorldState before creating an object.
	if !w.write {
		return nil, tx.ErrNotWrite
	}

	// Prepare the object creation entry for the transaction batch.
	t, err := NewTxCreateObject(key, rootRef)
	if err != nil {
		return nil, err
	}

	// Hold the WorldState lock through object creation.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject object creation after the WorldState is discarded.
	if w.discarded {
		return nil, tx.ErrDiscarded
	}

	// Create the underlying object and release a failed handle.
	obj, err := w.world.CreateObject(ctx, key, rootRef)
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, err
	}

	// Record the creation and return the transaction-aware object.
	w.recordLocked(t, nil)
	return NewObjectState(w, key, obj), nil
}

// RenameObject renames an object key and updates associated graph quads.
func (w *WorldState) RenameObject(ctx context.Context, oldKey, newKey string, descendants bool) (world.ObjectState, error) {
	// Require a writable WorldState before renaming an object.
	if !w.write {
		return nil, tx.ErrNotWrite
	}

	// Hold the WorldState lock through object renaming.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject object renaming after the WorldState is discarded.
	if w.discarded {
		return nil, tx.ErrDiscarded
	}

	// Collect the object keys that the rename will change.
	renames, err := collectObjectRenames(ctx, w.world, oldKey, newKey, descendants)
	if err != nil {
		return nil, err
	}

	// Rename the underlying object and release a failed handle.
	obj, err := w.world.RenameObject(ctx, oldKey, newKey, descendants)
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, err
	}

	// Record every renamed object in the transaction batch.
	for _, rename := range renames {
		t, err := NewTxRenameObject(rename.oldKey, rename.newKey)
		if err != nil {
			world.ReleaseObjectState(obj)
			return nil, err
		}
		w.txBatch.Txs = append(w.txBatch.Txs, t)
	}
	return NewObjectState(w, newKey, obj), nil
}

func collectObjectRenames(ctx context.Context, ws world.WorldStateObject, oldKey, newKey string, descendants bool) ([]objectRename, error) {
	// Start with the root object rename and stop when descendants are excluded.
	renames := []objectRename{{oldKey: oldKey, newKey: newKey}}
	if !descendants || oldKey == newKey {
		return renames, nil
	}

	// Open the descendant object iterator for the source key.
	iter := ws.IterateObjects(ctx, oldKey+"/", false)
	defer iter.Close()

	// Collect each descendant object key under its new prefix.
	for iter.Next() {
		key := iter.Key()
		next, ok := rewriteObjectKeyPrefix(key, oldKey, newKey)
		if !ok {
			continue
		}
		renames = append(renames, objectRename{oldKey: key, newKey: next})
	}
	if err := iter.Err(); err != nil {
		return nil, err
	}

	// Order the rename entries so parents replay before children.
	slices.SortFunc(renames, func(a, b objectRename) int {
		return len(a.oldKey) - len(b.oldKey)
	})
	return renames, nil
}

func rewriteObjectKeyPrefix(key, oldKey, newKey string) (string, bool) {
	if key == oldKey {
		return newKey, true
	}
	prefix := oldKey + "/"
	if !strings.HasPrefix(key, prefix) {
		return key, false
	}
	return newKey + key[len(oldKey):], true
}

type objectRename struct {
	oldKey string
	newKey string
}

// DeleteObject deletes an object and associated graph quads by ID.
// Calls DeleteGraphObject internally.
// Returns false, nil if not found.
func (w *WorldState) DeleteObject(ctx context.Context, key string) (bool, error) {
	// Require a writable WorldState before deleting an object.
	if !w.write {
		return false, tx.ErrNotWrite
	}

	// Prepare the object deletion entry for the transaction batch.
	t, err := NewTxDeleteObject(key)
	if err != nil {
		return false, err
	}

	// Hold the WorldState lock through object deletion.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject object deletion after the WorldState is discarded.
	if w.discarded {
		return false, tx.ErrDiscarded
	}

	// Delete the underlying object and stop when it is absent.
	deleted, err := w.world.DeleteObject(ctx, key)
	if err != nil || !deleted {
		return false, err
	}

	// Record the successful object deletion in the transaction batch.
	w.txBatch.Txs = append(w.txBatch.Txs, t)
	return true, nil
}

// DeleteObjects deletes a batch of objects and their graph quads in one
// sorted pass, recording one TxDeleteObject per removed key in the ascending
// order the batch removed them. These are the entries DeleteObject on each
// key in that order records, so replicas replay the same World.
func (w *WorldState) DeleteObjects(ctx context.Context, keys []string) ([]bool, error) {
	// Require a writable WorldState before deleting objects.
	if !w.write {
		return nil, tx.ErrNotWrite
	}

	// Hold the WorldState lock through the batch deletion.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject the batch after the WorldState is discarded.
	if w.discarded {
		return nil, tx.ErrDiscarded
	}

	// Delete the batch through the underlying World.
	deleted, err := w.world.DeleteObjects(ctx, keys)
	if err != nil {
		return nil, err
	}

	// Record each removed key in the transaction batch in the order applied.
	for _, key := range world.DeletedObjectKeys(keys, deleted) {
		t, err := NewTxDeleteObject(key)
		if err != nil {
			return nil, err
		}
		w.txBatch.Txs = append(w.txBatch.Txs, t)
	}
	return deleted, nil
}

// HasObject reports whether an object exists at key by forwarding to the wrapped
// state, which may answer from its transaction-local object memo.
func (w *WorldState) HasObject(ctx context.Context, key string) (bool, error) {
	w.mtx.Lock()
	defer w.mtx.Unlock()

	if w.discarded {
		return false, tx.ErrDiscarded
	}

	return w.world.HasObject(ctx, key)
}

// AccessCayleyGraph calls a callback with a temporary Cayley graph handle.
// All accesses of the handle should complete before returning cb.
// Try to make access (queries) as short as possible.
// Write operations will fail if the store is read-only.
func (w *WorldState) AccessCayleyGraph(ctx context.Context, write bool, cb func(ctx context.Context, h world.CayleyHandle) error) error {
	w.mtx.Lock()
	defer w.mtx.Unlock()

	if w.discarded {
		return tx.ErrDiscarded
	}

	// note: force write to false, WorldState only allows ApplyObjectOp and
	// ApplyWorldOp here.
	return w.world.AccessCayleyGraph(ctx, false, cb)
}

// LookupGraphQuads searches for graph quads in the store.
func (w *WorldState) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	w.mtx.Lock()
	defer w.mtx.Unlock()

	if w.discarded {
		return nil, tx.ErrDiscarded
	}

	return w.world.LookupGraphQuads(ctx, filter, limit)
}

// IterateGraphQuads streams graph quads under the lock. cb must not call back
// into the WorldState.
func (w *WorldState) IterateGraphQuads(ctx context.Context, filter world.GraphQuad, cb func(world.GraphQuad) error) error {
	// Hold the lock for the whole read.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Refuse a discarded state.
	if w.discarded {
		return tx.ErrDiscarded
	}

	// Stream through the wrapped World.
	return w.world.IterateGraphQuads(ctx, filter, cb)
}

// LookupGraphQuadsBatch searches for graph quads for each filter in one locked read.
func (w *WorldState) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	w.mtx.Lock()
	defer w.mtx.Unlock()

	if w.discarded {
		return nil, tx.ErrDiscarded
	}

	return w.world.LookupGraphQuadsBatch(ctx, filters, limitPerFilter)
}

// ListGraphEdgeBuckets lists edge buckets in one locked read.
func (w *WorldState) ListGraphEdgeBuckets(ctx context.Context, query *world.GraphEdgeBucketQuery) ([]*world.GraphEdgeBucket, error) {
	w.mtx.Lock()
	defer w.mtx.Unlock()

	if w.discarded {
		return nil, tx.ErrDiscarded
	}

	return w.world.ListGraphEdgeBuckets(ctx, query)
}

// QueryGraphPath executes a bounded graph traversal.
func (w *WorldState) QueryGraphPath(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	w.mtx.Lock()
	defer w.mtx.Unlock()

	if w.discarded {
		return nil, tx.ErrDiscarded
	}

	return w.world.QueryGraphPath(ctx, query)
}

// ListTypeCounts retains the transaction lock to read the type counts.
func (w *WorldState) ListTypeCounts(ctx context.Context) ([]*world.TypeCount, error) {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if w.discarded {
		return nil, tx.ErrDiscarded
	}
	return w.world.ListTypeCounts(ctx)
}

// ListObjectsWithType retains the transaction lock for one typed subject page.
func (w *WorldState) ListObjectsWithType(ctx context.Context, typeID, startAfter string, limit uint32) ([]string, bool, error) {
	// Reject a discarded transaction before reading its World.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if w.discarded {
		return nil, false, tx.ErrDiscarded
	}

	// Preserve the underlying World's page and graph-index cursor.
	return w.world.ListObjectsWithType(ctx, typeID, startAfter, limit)
}

// SetGraphQuad sets a quad in the graph store.
func (w *WorldState) SetGraphQuad(ctx context.Context, q world.GraphQuad) error {
	// Require a writable WorldState before setting a graph quad.
	if !w.write {
		return tx.ErrNotWrite
	}

	// Prepare the graph quad insertion entry for the transaction batch.
	t, err := NewTxSetGraphQuad(world.GraphQuadToQuad(q))
	if err != nil {
		return err
	}

	// Hold the WorldState lock through graph quad insertion.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject graph quad insertion after the WorldState is discarded.
	if w.discarded {
		return tx.ErrDiscarded
	}

	// Insert the quad into the underlying World graph.
	if err := w.world.SetGraphQuad(ctx, q); err != nil {
		return err
	}

	// Record the successful graph quad insertion in the transaction batch.
	w.txBatch.Txs = append(w.txBatch.Txs, t)
	return nil
}

// DeleteGraphQuad deletes a quad from the graph store.
// Note: if quad did not exist, returns nil.
func (w *WorldState) DeleteGraphQuad(ctx context.Context, q world.GraphQuad) error {
	// Require a writable WorldState before deleting a graph quad.
	if !w.write {
		return tx.ErrNotWrite
	}

	// Prepare the graph quad deletion entry for the transaction batch.
	t, err := NewTxDeleteGraphQuad(world.GraphQuadToQuad(q))
	if err != nil {
		return err
	}

	// Hold the WorldState lock through graph quad deletion.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject graph quad deletion after the WorldState is discarded.
	if w.discarded {
		return tx.ErrDiscarded
	}

	// Delete the quad from the underlying World graph.
	if err := w.world.DeleteGraphQuad(ctx, q); err != nil {
		return err
	}

	// Record the successful graph quad deletion in the transaction batch.
	w.txBatch.Txs = append(w.txBatch.Txs, t)
	return nil
}

// DeleteGraphObject deletes all quads with Subject or Object set to value.
//
// It records one TxDeleteGraphQuad per quad it deletes, in the order it deletes
// them, so a replica that replays the batch deletes the same quads.
func (w *WorldState) DeleteGraphObject(ctx context.Context, value string) error {
	// Require a writable WorldState, and ignore an empty key.
	if !w.write {
		return tx.ErrNotWrite
	}
	if value == "" {
		return nil
	}

	// Hold the WorldState lock from the lookup through the last deletion.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject graph deletion after the WorldState is discarded.
	if w.discarded {
		return tx.ErrDiscarded
	}

	// Collect the outgoing and incoming quads before deleting any.
	node := world.KeyToGraphValue(value).String()
	found, err := w.world.LookupGraphQuadsBatch(ctx, []world.GraphQuad{
		world.NewGraphQuad(node, "", "", ""),
		world.NewGraphQuad("", "", node, ""),
	}, 0)
	if err != nil {
		return err
	}

	// Delete and record each quad. A quad from the node to itself is in both
	// lists, so record it once.
	seen := make(map[string]struct{})
	for _, q := range slices.Concat(found...) {
		t, err := NewTxDeleteGraphQuad(world.GraphQuadToQuad(q))
		if err != nil {
			return err
		}
		data, err := t.MarshalVT()
		if err != nil {
			return err
		}
		if _, ok := seen[string(data)]; ok {
			continue
		}
		seen[string(data)] = struct{}{}
		if err := w.world.DeleteGraphQuad(ctx, q); err != nil {
			return err
		}
		w.txBatch.Txs = append(w.txBatch.Txs, t)
	}
	return nil
}

// GetTxBatch returns the transaction batch. Call it after Commit or Discard.
func (w *WorldState) GetTxBatch() *TxBatch {
	w.mtx.Lock()
	defer w.mtx.Unlock()

	return w.txBatch
}

// takeSetRootsLocked returns the roots the underlying World set since the last
// take. Caller holds mtx.
//
// Invariant: every same-bucket object root an applied operation set is
// referenced in its batch entry: the root of a create or set in the entry
// itself, and the roots an operation set in its SetRoots, which ApplyWorldOp
// and ApplyObjectOp fill by taking the roots before and after the apply. Replay
// holds both while the entry is above the checkpoint (Tx.PayloadRefs), so a
// durable operation never references an object root its store may drop. The one
// exception is a root the operation marked with world.WithRebuiltRoot, whose
// blocks applying the entry again builds.
func (w *WorldState) takeSetRootsLocked() []*block.BlockRef {
	return w.world.TakeSetRoots()
}

// recordLocked appends the batch entry of an applied op or of an object
// create or set, with the payload roots of op when it is a payload operation.
// Caller holds mtx.
func (w *WorldState) recordLocked(entry *Tx, op world.Operation) {
	w.txBatch.Txs = append(w.txBatch.Txs, entry)
	if pop, ok := op.(world.PayloadOperation); ok {
		w.payloads = append(w.payloads, pop.GetPayloadRefs()...)
	}
}

// PayloadRoots returns every root the recorded batch references as a payload,
// the roots PayloadRefs of the batch returns, without decoding an operation:
// the object roots each entry records, including one a later entry replaces or
// deletes, and the payload roots of each payload operation. The writer stores
// each of them with the operation, since the committed World need not reach
// any of them.
func (w *WorldState) PayloadRoots() []*block.BlockRef {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	return slices.Concat(w.txBatch.objectRoots(), w.payloads)
}

// Commit commits the transaction to storage.
// Can return an error to indicate tx failure.
func (w *WorldState) Commit(ctx context.Context) error {
	// Hold the WorldState lock while closing the transaction.
	w.mtx.Lock()
	defer w.mtx.Unlock()

	// Reject a WorldState that has already been discarded.
	if w.discarded {
		return tx.ErrDiscarded
	}

	// Close the WorldState to further transaction operations.
	w.discarded = true
	return nil
}

// Discard cancels the transaction and discards all txs.
func (w *WorldState) Discard() {
	// note: mark the tx as discarded
	w.mtx.Lock()
	defer w.mtx.Unlock()

	if !w.discarded {
		w.discarded = true
		w.txBatch.Txs = nil
	}
}

// _ is a type assertion
var (
	_ world.Tx               = (*WorldState)(nil)
	_ world.ObjectRootWaiter = (*WorldState)(nil)
)
