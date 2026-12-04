package bstore

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	"github.com/s4wave/spacewave/net/hash"
)

// NoopReclaim provides default no-op implementations for BlockStore methods
// that only apply to stores with file tiers, upload queues, or storage reclaim.
type NoopReclaim struct{}

// GetFileSegments returns nil because the store links no files.
func (NoopReclaim) GetFileSegments() *block_store_filesegment.Store {
	return nil
}

// ReclaimStorage returns zero because the store owns no reclaimable storage.
func (NoopReclaim) ReclaimStorage(context.Context, ReclaimFence) (time.Time, error) {
	return time.Time{}, nil
}

// ProbeSequence returns zero because the store uploads nothing.
func (NoopReclaim) ProbeSequence() uint64 {
	return 0
}

// ListLeasedRoots lists none because the store holds no upload-leased roots.
func (NoopReclaim) ListLeasedRoots(context.Context, func(*block.BlockRef) error) error {
	return nil
}

// HoldReleases returns zero because the store lists no leased roots.
func (NoopReclaim) HoldReleases() uint64 {
	return 0
}

// ForwardingStore delegates standard BlockStore operations to an inner write
// store and an optional read store, and owns the lifecycle decoded-block cache.
type ForwardingStore struct {
	NoopReclaim
	// Store provides writes, identity, and durability.
	Store block_store.Store
	// ReadStore optionally routes reads; when nil, reads fall back to Store.
	ReadStore block_store.Store
	// DecodedBlocks is the lifecycle-owned decoded-block cache.
	DecodedBlocks *block.DecodedBlockCache
}

// ReadOwner returns ReadStore when configured, otherwise Store.
func (f *ForwardingStore) ReadOwner() block_store.Store {
	if f.ReadStore != nil {
		return f.ReadStore
	}
	return f.Store
}

// GetID returns the inner store id.
func (f *ForwardingStore) GetID() string {
	return f.Store.GetID()
}

// GetHashType returns the inner store hash type.
func (f *ForwardingStore) GetHashType() hash.HashType {
	return f.Store.GetHashType()
}

// GetSupportedFeatures returns the native feature bitset for the inner store.
func (f *ForwardingStore) GetSupportedFeatures() block.StoreFeature {
	return f.Store.GetSupportedFeatures()
}

// GetDecodedBlockCache returns the lifecycle-owned decoded-block cache.
func (f *ForwardingStore) GetDecodedBlockCache() *block.DecodedBlockCache {
	return f.DecodedBlocks
}

// InvalidateDecodedBlockRef removes decoded-cache entries for ref.
func (f *ForwardingStore) InvalidateDecodedBlockRef(ctx context.Context, ref *block.BlockRef) {
	f.DecodedBlocks.InvalidateRef(ctx, ref)
}

// InvalidateBatchTombstones removes decoded-cache entries for tombstoned batch entries.
func (f *ForwardingStore) InvalidateBatchTombstones(ctx context.Context, entries []*block.PutBatchEntry) {
	for _, entry := range entries {
		if entry != nil && entry.Tombstone {
			f.InvalidateDecodedBlockRef(ctx, entry.Ref)
		}
	}
}

// PutBlock forwards writes to the inner store.
func (f *ForwardingStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	return f.Store.PutBlock(ctx, data, opts)
}

// GetBlock forwards reads to the active read owner.
func (f *ForwardingStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	return f.ReadOwner().GetBlock(ctx, ref)
}

// GetStoredBlock forwards stored-block reads to the active read owner.
func (f *ForwardingStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return f.ReadOwner().GetStoredBlock(ctx, ref)
}

// GetStoredBlockBatch forwards batched stored-block reads to the active read owner.
func (f *ForwardingStore) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	return block.GetStoredBlockBatch(ctx, f.ReadOwner(), refs, fn)
}

// GetBlockExists forwards existence probes to the active read owner.
func (f *ForwardingStore) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	return f.ReadOwner().GetBlockExists(ctx, ref)
}

// GetBlockExistsBatch forwards batched existence probes to the active read owner.
func (f *ForwardingStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return f.ReadOwner().GetBlockExistsBatch(ctx, refs)
}

// StatBlock forwards stat probes to the active read owner.
func (f *ForwardingStore) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	return f.ReadOwner().StatBlock(ctx, ref)
}

// Sync forwards the durability barrier to the inner store.
func (f *ForwardingStore) Sync(ctx context.Context) (bool, error) {
	return f.Store.Sync(ctx)
}
