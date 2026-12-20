package kvtx

import (
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/hash"
)

// scopedStoreReader serves a Volume's read-only operations from one pinned
// kvtx read transaction, keeping block bytes, child lists, and liveness
// presence checks on the same snapshot without opening nested transactions.
type scopedStoreReader struct {
	// base carries the owning Volume and read generation for chunk helpers.
	base storeReader
	// volume is the owning Volume.
	volume *Volume
	// tx is the pinned read-only kvtx transaction.
	tx kvtx.Tx
	// gen is the durable removal generation recorded before tx opened.
	gen uint64
	// settled caches whether the Volume was already Settled before tx opened.
	settled bool
	// mtx serializes operations on tx and guards closed.
	mtx sync.Mutex
	// closed reports that release has discarded tx.
	closed bool
}

// newScopedStoreReader opens a single read-only transaction on r.volume for
// bounded read scopes on plain atomic kvtx Volumes.
func newScopedStoreReader(ctx context.Context, r storeReader) (*scopedStoreReader, func(), error) {
	// Capture the removal generation before opening tx, then load settled
	// after tx opens so a concurrent reopen clearing settled cannot race
	// ahead of the snapshot (see settledFlag in settle.go).
	gen := block.DurableReadGeneration()
	tx, err := r.volume.kvtxStore.NewTransaction(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	settled := settledWord(r.volume.settled.load())
	scoped := &scopedStoreReader{
		base:    storeReader{StoreOps: r.StoreOps, volume: r.volume, scoped: true, gen: gen},
		volume:  r.volume,
		tx:      tx,
		gen:     gen,
		settled: settled,
	}
	return scoped, scoped.release, nil
}

// GetHashType returns the preferred block hash type of the owning Volume.
func (r *scopedStoreReader) GetHashType() hash.HashType {
	return r.volume.GetHashType()
}

// GetSupportedFeatures returns the supported store feature flags.
func (r *scopedStoreReader) GetSupportedFeatures() block.StoreFeature {
	return r.volume.GetSupportedFeatures()
}

// BeginReadOperation returns r itself because it already holds one pinned
// read snapshot.
func (r *scopedStoreReader) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return r, func() {}, nil
}

// PutBlock rejects writes on a read-only scope.
func (r *scopedStoreReader) PutBlock(context.Context, []byte, *block.PutOpts) (*block.BlockRef, bool, error) {
	return nil, false, block_store_kvtx.ErrReadOperationReadOnly
}

// PutBlockBatch rejects writes on a read-only scope.
func (r *scopedStoreReader) PutBlockBatch(context.Context, []*block.PutBatchEntry) ([]bool, error) {
	return nil, block_store_kvtx.ErrReadOperationReadOnly
}

// RmBlock rejects removals on a read-only scope.
func (r *scopedStoreReader) RmBlock(context.Context, *block.BlockRef) error {
	return block_store_kvtx.ErrReadOperationReadOnly
}

// Sync reports true because a read scope writes nothing.
func (r *scopedStoreReader) Sync(context.Context) (bool, error) {
	return true, nil
}

// GetRoot returns the block the Volume's own root name holds in the pinned
// snapshot, or nil when free.
func (r *scopedStoreReader) GetRoot(ctx context.Context, name string) (*block.BlockRef, error) {
	// Read and parse the named root entry under r.mtx.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if r.closed {
		return nil, block_store_kvtx.ErrReadOperationClosed
	}
	entry, err := OpenRecords(r.tx).GetRoot(ctx, "", name)
	if err != nil || entry == nil {
		return nil, err
	}
	ref, _, err := block_gc.ParseBlockKey(entry.TargetKey())
	return ref, err
}

// ListRoots lists the Volume's own roots matching prefix from the pinned
// snapshot, invoking fn outside r.mtx.
func (r *scopedStoreReader) ListRoots(ctx context.Context, prefix string, fn func(block.NamedRoot) error) error {
	// Snapshot the matching roots under r.mtx.
	r.mtx.Lock()
	if r.closed {
		r.mtx.Unlock()
		return block_store_kvtx.ErrReadOperationClosed
	}
	var roots []block.NamedRoot
	err := OpenRecords(r.tx).ListRoots(ctx, "", prefix, func(name string, entry *block_gc.RootEntry) error {
		ref, _, err := block_gc.ParseBlockKey(entry.TargetKey())
		if err != nil {
			return err
		}
		roots = append(roots, block.NamedRoot{Name: name, Ref: ref, Lease: entry.GetLease()})
		return nil
	})
	r.mtx.Unlock()
	if err != nil {
		return err
	}

	// Deliver each root outside r.mtx.
	for _, root := range roots {
		if err := fn(root); err != nil {
			return err
		}
	}
	return nil
}

// SetRoots rejects root mutations on a read-only scope.
func (r *scopedStoreReader) SetRoots(context.Context, []*block.PutBatchEntry, []block.NamedRoot) error {
	return block_store_kvtx.ErrReadOperationReadOnly
}

// GetBlock reads ref from the pinned transaction, verifies its content hash,
// and marks a found block durable.
func (r *scopedStoreReader) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Validate and encode the block key before taking the transaction lock.
	if err := ref.Validate(false); err != nil {
		return nil, false, r.volume.noteCorrupt(err)
	}
	rm, err := ref.MarshalKey()
	if err != nil {
		return nil, false, r.volume.noteCorrupt(err)
	}
	key := r.volume.kvKey.GetBlockKey(rm)

	// Read from the pinned snapshot under mtx.
	r.mtx.Lock()
	if r.closed {
		r.mtx.Unlock()
		return nil, false, block_store_kvtx.ErrReadOperationClosed
	}
	data, found, err := r.tx.Get(ctx, key)
	r.mtx.Unlock()
	if err != nil {
		return nil, false, r.volume.noteCorrupt(err)
	}
	if !found {
		return nil, false, nil
	}

	// Verify the stored bytes and mark the read durable.
	if err := block.VerifyRead(ref, data, ""); err != nil {
		return nil, false, r.volume.noteCorrupt(err)
	}
	block.MarkDurableRead(ctx, ref, r.gen)
	return data, true, nil
}

// GetStoredBlock reads ref and its child list from the pinned transaction.
func (r *scopedStoreReader) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Fetch the single block and its child list under r.mtx.
	r.mtx.Lock()
	if r.closed {
		r.mtx.Unlock()
		return nil, block_store_kvtx.ErrReadOperationClosed
	}
	out, errs, err := r.base.readStoredBlockChunkBatched(ctx, r.tx, r.gen, []*block.BlockRef{ref})
	r.mtx.Unlock()
	if err != nil {
		return nil, err
	}
	return out[0], errs[0]
}

// GetStoredBlockBatch reads refs and their child lists in bounded batched
// chunks from the pinned transaction, releasing mtx before calling fn.
func (r *scopedStoreReader) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	// Skip empty batches.
	if len(refs) == 0 {
		return nil
	}

	// Process refs in chunks so each callback runs outside r.mtx.
	for lo := 0; lo < len(refs); lo += storedBlockChunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		hi := min(lo+storedBlockChunkSize, len(refs))
		r.mtx.Lock()
		if r.closed {
			r.mtx.Unlock()
			return block_store_kvtx.ErrReadOperationClosed
		}
		out, errs, err := r.base.readStoredBlockChunkBatched(ctx, r.tx, r.gen, refs[lo:hi])
		r.mtx.Unlock()
		if err != nil {
			return err
		}
		for i := range out {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := fn(lo+i, out[i], errs[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// GetBlockExists checks ref presence on the pinned transaction, hiding blocks
// that Volume.hideAbsent treats as absent.
func (r *scopedStoreReader) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	exists, err := r.GetBlockExistsBatch(ctx, []*block.BlockRef{ref})
	if err != nil {
		return false, err
	}
	return exists[0], nil
}

// GetBlockExistsBatch checks presence for refs in one batched lookup on the
// pinned transaction, hiding blocks that Volume.hideAbsent treats as absent.
func (r *scopedStoreReader) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Skip empty requests and build block keys before locking.
	if len(refs) == 0 {
		return []bool{}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keys := make([][]byte, len(refs))
	for i, ref := range refs {
		rm, err := ref.MarshalKey()
		if err != nil {
			return nil, err
		}
		keys[i] = r.volume.kvKey.GetBlockKey(rm)
	}

	// Query block existence and apply hideAbsent inside the same snapshot.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if r.closed {
		return nil, block_store_kvtx.ErrReadOperationClosed
	}
	exists, err := kvtx.ExistsBatch(ctx, r.tx, keys)
	if err != nil {
		return nil, err
	}
	if err := r.hideAbsentLocked(ctx, refs, exists); err != nil {
		return nil, err
	}
	return exists, nil
}

// MarkedBatch reports which blocks in refs already carry the current verifier
// mark on their stored kindChildren record, reading from r's pinned snapshot so
// Stage 2 leaf-mark checks share the slice's background block cache.
func (r *scopedStoreReader) MarkedBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Skip empty requests before taking r.mtx.
	if len(refs) == 0 {
		return []bool{}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Read kindChildren marks inside the pinned read transaction.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if r.closed {
		return nil, block_store_kvtx.ErrReadOperationClosed
	}
	return block_gc.MarkedBatchInRecords(ctx, OpenRecords(r.tx), refs)
}

// StatBlock returns size metadata for ref from the pinned transaction.
func (r *scopedStoreReader) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	// Encode the key before locking.
	rm, err := ref.MarshalKey()
	if err != nil {
		return nil, err
	}
	key := r.volume.kvKey.GetBlockKey(rm)

	// Read presence and stored byte length from the pinned snapshot.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if r.closed {
		return nil, block_store_kvtx.ErrReadOperationClosed
	}
	data, found, err := r.tx.Get(ctx, key)
	if err != nil || !found {
		return nil, err
	}
	return &block.BlockStat{Ref: ref, Size: int64(len(data))}, nil
}

// hideAbsentLocked hides blocks that Volume.hideAbsent treats as absent using
// r.tx while r.mtx is held.
func (r *scopedStoreReader) hideAbsentLocked(ctx context.Context, refs []*block.BlockRef, exists []bool) error {
	// Skip liveness checks when the Volume cannot hide blocks.
	if !r.volume.atomic || r.settled || r.volume.hidesNone.Load() {
		return nil
	}

	// Read the generation and check each present ref inside r.tx.
	rec := OpenRecords(r.tx)
	if r.volume.heldFormat() {
		rec.SetHeldFormat(true)
	}
	if _, err := rec.GetState(ctx); err != nil || rec.Settled() {
		return err
	}
	for i, ref := range refs {
		if !exists[i] {
			continue
		}
		hidden, err := rec.Hidden(ctx, ref)
		if err != nil {
			return err
		}
		exists[i] = !hidden
	}
	return nil
}

// release discards the pinned transaction and marks the scope closed.
func (r *scopedStoreReader) release() {
	r.mtx.Lock()
	if !r.closed {
		r.closed = true
		r.tx.Discard()
	}
	r.mtx.Unlock()
}

// _ is a type assertion
var (
	_ block.StoreOps           = (*scopedStoreReader)(nil)
	_ block.StoredBlockBatcher = (*scopedStoreReader)(nil)
)
