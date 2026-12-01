package bstore

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	"github.com/sirupsen/logrus"
)

// BlockStore is the block store handle interface.
type BlockStore interface {
	// Store is the block store interface.
	block_store.Store
	// GetDecodedBlockCache returns the lifecycle-owned decoded-block cache.
	GetDecodedBlockCache() *block.DecodedBlockCache
	// GetFileSegments returns the store serving blocks from the files linked
	// on this Device, or nil when the store cannot link files.
	GetFileSegments() *block_store_filesegment.Store
	// ReclaimStorage drops the blocks no live root reaches from its storage
	// backend. fence runs after the backend lists its blocks and before it
	// drops any. When fence returns, every writer that may still reference
	// a dropped block must upload it again. A store without a storage
	// backend, or whose backend judges the pass would cost more than the
	// storage it frees, returns without calling fence.
	//
	// Returns the time a pass next comes due if the store is not written
	// again, or zero when none will. Asking again at that time runs the last
	// pass an idle store needs.
	ReclaimStorage(ctx context.Context, fence ReclaimFence) (time.Time, error)
	// ProbeSequence returns the storage catalog sequence that every upload
	// dedup probe of this store reads at or past, from now on, or zero when
	// the store has no catalog or has not read one. A writer's fence answer
	// carries it, so a reclaim pass retires a trash pack only once no writer
	// may still deduplicate an upload against it.
	ProbeSequence() uint64
	// ListLeasedRoots calls fn with each block this Device's open stages and
	// pins of the store hold outside its named roots. A writer may land a
	// root on such a block without storing it again, so a fence answer lists
	// them with the named roots. A store whose storage frees nothing it
	// cannot read back lists none, and one that cannot read its holders
	// returns block.ErrHeldUnknown.
	ListLeasedRoots(ctx context.Context, fn func(*block.BlockRef) error) error
	// HoldReleases returns a count that rises before each named root move and
	// each stage root release through this Device's handles of the store. A
	// fence answer reads it before and after its listing: a block can move
	// from a holder the listing has not read to one it has read only through
	// such a release, so a listing the count did not change across missed no
	// block. A store that lists no leased roots returns zero.
	HoldReleases() uint64
}

// ReclaimFence places every operation a writer started before the fence and
// returns the live roots: every block a writer may still reference is under
// one of them. It also returns the lowest ProbeSequence the writers answered
// with, zero when any answer lacked one. With copyRoots set, it also copies
// the graph of each root into the local store and holds it there until the
// pass ends, for a store that judges liveness by local existence.
type ReclaimFence func(ctx context.Context, copyRoots bool) (roots []*block.BlockRef, probeSeq uint64, err error)

// Validate validates the block store ref.
func (r *BlockStoreRef) Validate() error {
	return r.GetProviderResourceRef().Validate()
}

// GetLogger adds debug values to the logger.
func (r *BlockStoreRef) GetLogger(le *logrus.Entry) *logrus.Entry {
	return r.GetProviderResourceRef().GetLogger(le)
}
