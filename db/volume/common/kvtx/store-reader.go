package kvtx

import (
	"context"
	"runtime"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/s4wave/spacewave/db/block"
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
// generation before its snapshot opens.
func (r storeReader) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	// A read scope reads its snapshot for its life.
	if r.scoped {
		return r, func() {}, nil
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

	// Select the block store view backed by tx, or decline if a separate domain
	// owns block storage without BlockTx.
	var blk block.StoreOps
	if btx, ok := tx.(BlockTx); ok {
		blk = btx.GetBlockStore()
	} else if _, hasDomain := r.volume.kvtxStore.(BlockDomain); !hasDomain {
		blk = block_store_kvtx.NewKVTxBlock(r.volume.kvKey, kvtx.NewTxStore(tx), r.volume.GetHashType())
	} else {
		return nil, nil, false, nil
	}

	// Read each block and its child list inside the same snapshot.
	rec := OpenRecords(tx)
	out := make([]*block.StoredBlock, len(refs))
	errs := make([]error, len(refs))
	for i, ref := range refs {
		if ctx.Err() != nil {
			return nil, nil, true, ctx.Err()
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
	return out, errs, true, nil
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
	return eg.Wait()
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
