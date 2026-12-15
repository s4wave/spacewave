package packcopy

import (
	"context"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// isBudgetOrSlowDown reports whether err is ErrBudget or ErrSlowDown.
func isBudgetOrSlowDown(err error) bool {
	return errors.Is(err, ErrBudget) || errors.Is(err, ErrSlowDown)
}

// WriteThroughSource wraps a remote Source and tees every verified block it
// serves into a BlockPutter (such as a writable measure cache), implementing
// both Source and BatchSource.
type WriteThroughSource struct {
	// src is the wrapped remote source.
	src Source
	// cache receives verified blocks served by src, or nil for counting only.
	cache BlockPutter
	// reads counts verified blocks served by src.
	reads atomic.Uint64
	// bytes counts payload bytes of verified blocks served by src.
	bytes atomic.Uint64
}

// NewWriteThroughSource wraps src so verified blocks it serves are written to
// cache (when non-nil) and counted.
func NewWriteThroughSource(src Source, cache BlockPutter) *WriteThroughSource {
	return &WriteThroughSource{src: src, cache: cache}
}

// Reads returns the number of verified blocks served by the wrapped source.
func (w *WriteThroughSource) Reads() uint64 {
	return w.reads.Load()
}

// Bytes returns the total block bytes served by the wrapped source.
func (w *WriteThroughSource) Bytes() uint64 {
	return w.bytes.Load()
}

// GetStoredBlock reads one block from the wrapped source and tees verified
// bytes into the write-through cache.
func (w *WriteThroughSource) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Read the block from the remote source.
	stored, err := w.src.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil {
		return stored, err
	}

	// Verify before caching so corrupt remote bytes never poison the cache.
	if verr := ref.VerifyData(stored.Data, false); verr != nil {
		return nil, &block.CorruptError{Ref: ref}
	}
	w.recordAndCache(ref, stored)
	return stored, nil
}

// GetStoredBlockBatch reads refs in a batch when the wrapped source implements
// BatchSource, teeing every verified block into the write-through cache.
func (w *WriteThroughSource) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	// Delegate to the wrapped batcher when available.
	if batcher, ok := w.src.(BatchSource); ok {
		return batcher.GetStoredBlockBatch(ctx, refs, func(i int, stored *block.StoredBlock, err error) error {
			if err == nil && stored != nil {
				if verr := refs[i].VerifyData(stored.Data, false); verr != nil {
					return fn(i, nil, &block.CorruptError{Ref: refs[i]})
				}
				w.recordAndCache(refs[i], stored)
			}
			return fn(i, stored, err)
		})
	}

	// Fall back to sequential single-block reads when the wrapped source has no batcher.
	for i, ref := range refs {
		stored, err := w.GetStoredBlock(ctx, ref)
		if ferr := fn(i, stored, err); ferr != nil {
			return ferr
		}
	}
	return nil
}

// recordAndCache updates read counters and queues a verified block for caching.
func (w *WriteThroughSource) recordAndCache(ref *block.BlockRef, stored *block.StoredBlock) {
	w.reads.Add(1)
	w.bytes.Add(uint64(len(stored.Data)))
	if w.cache != nil {
		_ = w.cache.PutStoredBlock(ref, stored)
	}
}

// _ checks WriteThroughSource implements BatchSource.
var _ BatchSource = (*WriteThroughSource)(nil)
