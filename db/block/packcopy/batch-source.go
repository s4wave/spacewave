package packcopy

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// BatchSource is a Source that reads multiple blocks in one batch, such as a
// PackStore merging nearby pack extents into single range GETs or a SQLite
// store sharing one read transaction across a batch of lookups.
type BatchSource interface {
	Source
	// GetStoredBlockBatch reads each ref and calls fn with its index, stored
	// block (or nil when absent), and error.
	GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error
}

// LocalSource marks a Source whose reads are local (disk or memory), so a
// batched copy walk expands local hits before flushing remote misses together.
type LocalSource interface {
	// IsLocal reports whether the source serves from local storage.
	IsLocal() bool
}

// BlockPutter persists verified blocks fetched from remote sources into a
// local write-through cache.
type BlockPutter interface {
	// PutStoredBlock queues one verified block for persistent caching.
	PutStoredBlock(ref *block.BlockRef, stored *block.StoredBlock) error
	// Flush commits any buffered blocks to durable storage.
	Flush() error
}

// isLocalSource reports whether src declares itself local.
func isLocalSource(src Source) bool {
	ls, ok := src.(LocalSource)
	return ok && ls.IsLocal()
}
