package kvtx

import (
	"context"
	"runtime"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	"github.com/s4wave/spacewave/db/kvtx"
)

// storedBlockChunkSize bounds how many blocks one read transaction in
// storeReader.GetStoredBlockBatch reads, keeping snapshots short while
// amortizing transaction setup across the chunk.
const storedBlockChunkSize = 64

// storedBlockMaxWorkers caps parallel chunk readers in GetStoredBlockBatch.
const storedBlockMaxWorkers = 8

// storeReader reads and writes a Volume's blocks in its store and reports
// what the decoded-block cache needs: a block the store serves is durable,
// since the store is the Volume's committed store, and every removal from it
// reports itself (RmBlock, tombstones, and physicalTx). The calls it does not
// override go to the store as they are.
type storeReader struct {
	// StoreOps reads and writes the applied blocks.
	block.StoreOps
	// volume serves the child lists of stored blocks.
	volume *Volume
	// scoped is set in a read scope, which reads one store snapshot.
	scoped bool
	// gen is the removal generation recorded before a read scope's snapshot
	// opened. Outside a read scope each read records its own generation.
	gen uint64
}

// BeginReadOperation opens a read scope on the store, recording the removal
// generation before its snapshot opens. On plain atomic kvtx Volumes it pins
// one shared read-only kvtx transaction so block reads, batched stored-block
// reads, child-list lookups, and hideAbsent checks reuse one snapshot without
// opening nested transactions.
func (r storeReader) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	// A read scope reads its snapshot for its life.
	if r.scoped {
		return r, func() {}, nil
	}

	// Pin a single kvtx transaction on plain atomic Volumes without a separate
	// BlockDomain.
	if r.volume != nil && r.volume.atomic {
		if _, hasDomain := r.volume.kvtxStore.(BlockDomain); !hasDomain {
			return newScopedStoreReader(ctx, r)
		}
	}

	// Record the removal generation, then open the snapshot.
	gen := block.DurableReadGeneration()
	scope, release, err := r.StoreOps.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return storeReader{StoreOps: scope, volume: r.volume, scoped: true, gen: gen}, release, nil
}

// PutBlockBatch writes a batch of blocks to the store, reporting its
// tombstones as removals.
func (r storeReader) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	defer block.InvalidateRemovedTombstones(entries)
	return r.StoreOps.PutBlockBatch(ctx, entries)
}

// readGen returns the removal generation for a read about to open: the read
// scope's, or the current one outside a scope.
func (r storeReader) readGen() uint64 {
	if r.scoped {
		return r.gen
	}
	return block.DurableReadGeneration()
}

// GetBlock reads the store and marks a found block durable. A corrupt read
// identifies the volume and counts in its health.
func (r storeReader) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Read the block, counting a corrupt read in the health.
	gen := r.readGen()
	data, found, err := r.StoreOps.GetBlock(ctx, ref)
	if err != nil {
		return nil, false, r.volume.noteCorrupt(err)
	}

	// Mark a found block durable.
	if found {
		block.MarkDurableRead(ctx, ref, gen)
	}
	return data, found, nil
}

// readStoredBlockChunk reads refs and their child lists in one read-only
// transaction on an atomic kvtx Volume, returning handled=false when the
// store uses a separate non-BlockTx BlockDomain that must be read through
// StoreOps directly.
func (r storeReader) readStoredBlockChunk(ctx context.Context, refs []*block.BlockRef) ([]*block.StoredBlock, []error, bool, error) {
	// Open one read-only transaction shared by block bytes and child lists.
	gen := r.readGen()
	tx, err := r.volume.kvtxStore.NewTransaction(ctx, false)
	if err != nil {
		return nil, nil, true, err
	}
	defer tx.Discard()

	// Dispatch BlockTx stores sequentially, plain kvtx stores through batched
	// GetBatch so sorted background reads reuse worker scratch, and decline
	// separate non-BlockTx BlockDomains.
	if btx, ok := tx.(BlockTx); ok {
		out, errs, err := r.readStoredBlockChunkSeq(ctx, tx, btx.GetBlockStore(), gen, refs)
		return out, errs, true, err
	}
	if _, hasDomain := r.volume.kvtxStore.(BlockDomain); hasDomain {
		return nil, nil, false, nil
	}
	out, errs, err := r.readStoredBlockChunkBatched(ctx, tx, gen, refs)
	return out, errs, true, err
}

// readStoredBlockChunkBatched reads block bytes and child lists for refs in
// one kvtx.GetBatch call inside tx, preserving per-ref validation, hash
// verification, noteCorrupt, MarkDurableRead, and corruption isolation.
func (r storeReader) readStoredBlockChunkBatched(ctx context.Context, tx kvtx.Tx, gen uint64, refs []*block.BlockRef) ([]*block.StoredBlock, []error, error) {
	// Validate each ref and collect paired block and child-list keys.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	rec := OpenRecords(tx)
	out := make([]*block.StoredBlock, len(refs))
	errs := make([]error, len(refs))
	validIdx := make([]int, 0, len(refs))
	keys := make([][]byte, 0, 2*len(refs))
	for i, ref := range refs {
		if err := ref.Validate(false); err != nil {
			errs[i] = r.volume.noteCorrupt(err)
			continue
		}
		rm, err := ref.MarshalKey()
		if err != nil {
			errs[i] = r.volume.noteCorrupt(err)
			continue
		}
		validIdx = append(validIdx, i)
		keys = append(keys, r.volume.kvKey.GetBlockKey(rm), rec.ChildListKey(ref))
	}
	if len(keys) == 0 {
		return out, errs, nil
	}

	// Fetch all block bytes and child lists in one sorted GetBatch call; on a
	// non-context storage error fall back to per-ref reads inside the same tx
	// so healthy refs still succeed and corrupt refs isolate to errs[i].
	vals, found, err := kvtx.GetBatch(ctx, tx, keys)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		blk := block_store_kvtx.NewKVTxBlock(r.volume.kvKey, kvtx.NewTxStore(tx), r.volume.GetHashType())
		return r.readStoredBlockChunkSeq(ctx, tx, blk, gen, refs)
	}

	// Verify each found block, mark it durable, and decode its child list.
	for j, i := range validIdx {
		if !found[2*j] {
			continue
		}
		ref := refs[i]
		data := vals[2*j]
		if err := block.VerifyRead(ref, data, ""); err != nil {
			errs[i] = r.volume.noteCorrupt(err)
			continue
		}
		block.MarkDurableRead(block.BatchBlockContext(ctx, ref), ref, gen)
		stored := &block.StoredBlock{Data: data}
		if found[2*j+1] {
			children, source, err := block_gc.DecodeChildList(vals[2*j+1])
			if err != nil {
				errs[i] = err
				continue
			}
			if source.Recorded() && children == nil {
				children = []*block.BlockRef{}
			}
			stored.Refs, stored.RefsSource = children, source
		}
		out[i] = stored
	}
	return out, errs, nil
}

// readStoredBlockChunkSeq reads each block and its child list sequentially
// inside tx, used by BlockTx stores and as the corruption-isolation fallback.
func (r storeReader) readStoredBlockChunkSeq(
	ctx context.Context,
	tx kvtx.Tx,
	blk block.StoreOps,
	gen uint64,
	refs []*block.BlockRef,
) ([]*block.StoredBlock, []error, error) {
	// Read each block and its child list inside the same snapshot.
	rec := OpenRecords(tx)
	out := make([]*block.StoredBlock, len(refs))
	errs := make([]error, len(refs))
	for i, ref := range refs {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		stored, err := blk.GetStoredBlock(ctx, ref)
		if err != nil {
			errs[i] = r.volume.noteCorrupt(err)
			continue
		}
		if stored == nil {
			continue
		}
		block.MarkDurableRead(block.BatchBlockContext(ctx, ref), ref, gen)
		if !stored.RefsSource.Recorded() {
			children, source, err := rec.GetChildList(ctx, ref)
			if err != nil {
				errs[i] = err
				continue
			}
			if source.Recorded() && children == nil {
				children = []*block.BlockRef{}
			}
			stored.Refs, stored.RefsSource = children, source
		}
		out[i] = stored
	}
	return out, errs, nil
}

// GetStoredBlock reads a block with its child list: a store that knows its
// refs reports them, and the Volume's liveness records supply the rest, unknown
// for a block stored without one. On an atomic kvtx Volume outside a read
// scope, both reads share one snapshot transaction.
func (r storeReader) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Read block bytes and child list in one snapshot on atomic Volumes.
	if !r.scoped && r.volume != nil && r.volume.atomic {
		out, errs, handled, err := r.readStoredBlockChunk(ctx, []*block.BlockRef{ref})
		if err != nil {
			return nil, err
		}
		if handled {
			return out[0], errs[0]
		}
	}

	// Read the block and mark it durable.
	gen := r.readGen()
	stored, err := r.StoreOps.GetStoredBlock(ctx, ref)
	if err != nil {
		return nil, r.volume.noteCorrupt(err)
	}
	if stored == nil {
		return nil, nil
	}
	block.MarkDurableRead(ctx, ref, gen)

	// Fill in its child list, asserted only when the list is marked.
	if !stored.RefsSource.Recorded() {
		stored.Refs, stored.RefsSource, err = r.volume.GetChildList(ctx, ref)
	}
	return stored, err
}

// GetStoredBlockBatch reads refs in batched read-only snapshots on an atomic
// kvtx Volume (reading both block bytes and child lists in one transaction per
// chunk) and falls back to GetStoredBlockEach otherwise.
func (r storeReader) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	// Skip empty batches and fall back outside atomic unscoped Volumes.
	if len(refs) == 0 {
		return nil
	}
	if r.scoped || r.volume == nil || !r.volume.atomic {
		return block.GetStoredBlockEach(ctx, r, refs, fn)
	}

	// Fast path for a single chunk: one snapshot, no goroutine overhead.
	if len(refs) <= storedBlockChunkSize {
		out, errs, handled, err := r.readStoredBlockChunk(ctx, refs)
		if err != nil {
			return err
		}
		if !handled {
			return block.GetStoredBlockEach(ctx, r, refs, fn)
		}
		for i := range refs {
			if err := fn(i, out[i], errs[i]); err != nil {
				return err
			}
		}
		return nil
	}

	// Read larger batches in parallel chunks, serializing fn calls after each
	// chunk closes its snapshot.
	var mtx sync.Mutex
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(min(max(runtime.GOMAXPROCS(0), 1), storedBlockMaxWorkers))
	for lo := 0; lo < len(refs); lo += storedBlockChunkSize {
		if egCtx.Err() != nil {
			break
		}
		hi := min(lo+storedBlockChunkSize, len(refs))
		eg.Go(func() error {
			// Read the chunk in one snapshot, then deliver outcomes serialized.
			out, errs, handled, err := r.readStoredBlockChunk(egCtx, refs[lo:hi])
			if err != nil {
				return err
			}
			if !handled {
				return block.GetStoredBlockEach(egCtx, r, refs[lo:hi], func(i int, stored *block.StoredBlock, berr error) error {
					mtx.Lock()
					defer mtx.Unlock()
					return fn(lo+i, stored, berr)
				})
			}
			mtx.Lock()
			defer mtx.Unlock()
			for i := range out {
				if egCtx.Err() != nil {
					return egCtx.Err()
				}
				if err := fn(lo+i, out[i], errs[i]); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return err
	}

	// Report a context that ended between chunks: the refs of the chunks left
	// out reached no fn.
	return context.Cause(ctx)
}

// GetBlockExists reports whether the store holds ref, answering
// false for a block a put must store again, as Volume.hideAbsent describes.
func (r storeReader) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	// Check the store, then hide a block a put must store again.
	found, err := r.StoreOps.GetBlockExists(ctx, ref)
	if err != nil || !found {
		return found, err
	}
	exists := []bool{true}
	err = r.volume.hideAbsent(ctx, []*block.BlockRef{ref}, exists)
	return exists[0], err
}

// GetBlockExistsBatch reports whether the store holds each of refs,
// answering false for each block a put must store again, as
// Volume.hideAbsent describes.
func (r storeReader) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	exists, err := r.StoreOps.GetBlockExistsBatch(ctx, refs)
	if err != nil {
		return nil, err
	}
	return exists, r.volume.hideAbsent(ctx, refs, exists)
}

// RmBlock removes a block from the store and reports the removal.
func (r storeReader) RmBlock(ctx context.Context, ref *block.BlockRef) error {
	defer block.InvalidateRemovedBlock(ref)
	return r.StoreOps.RmBlock(ctx, ref)
}

// _ is a type assertion
var _ block.StoreOps = storeReader{}
