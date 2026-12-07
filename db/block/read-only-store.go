package block

import (
	"context"

	"github.com/s4wave/spacewave/db/tx"
)

// ReadOnlyStore reads through a store and rejects every write with
// tx.ErrNotWrite.
//
// OpenStage opens a writable stage on the inner store: a staging scope is the
// one way to write through read-only storage, and it owns what it writes.
type ReadOnlyStore struct {
	StoreOps
}

// NewReadOnlyStore wraps store so that it rejects writes.
func NewReadOnlyStore(store StoreOps) *ReadOnlyStore {
	return &ReadOnlyStore{StoreOps: store}
}

// BeginReadOperation opens a read scope that also rejects writes.
func (s *ReadOnlyStore) BeginReadOperation(ctx context.Context) (StoreOps, func(), error) {
	store, release, err := s.StoreOps.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return NewReadOnlyStore(store), release, nil
}

// PutBlock rejects the write.
func (s *ReadOnlyStore) PutBlock(context.Context, []byte, *PutOpts) (*BlockRef, bool, error) {
	return nil, false, tx.ErrNotWrite
}

// PutBlockBatch rejects the writes.
func (s *ReadOnlyStore) PutBlockBatch(context.Context, []*PutBatchEntry) ([]bool, error) {
	return nil, tx.ErrNotWrite
}

// RmBlock rejects the delete.
func (s *ReadOnlyStore) RmBlock(context.Context, *BlockRef) error {
	return tx.ErrNotWrite
}

// Sync has nothing to fence: the store accepted no writes.
func (s *ReadOnlyStore) Sync(context.Context) (bool, error) {
	return false, nil
}

// GetStoredStore returns the read-only stored view of the inner store, so a
// read-only view over a PendingStore does not report its kept blocks as
// stored. Over a store that keeps none it returns s.
func (s *ReadOnlyStore) GetStoredStore() StoreOps {
	if _, ok := s.StoreOps.(KeepsBlocks); !ok {
		return s
	}
	return NewReadOnlyStore(StoredStore(s.StoreOps))
}

// HoldsRoots reports whether the inner store holds roots.
func (s *ReadOnlyStore) HoldsRoots() bool {
	return HoldsRoots(s.StoreOps)
}

// SetRoots rejects the change of a named root.
func (s *ReadOnlyStore) SetRoots(context.Context, []*PutBatchEntry, []NamedRoot) error {
	return tx.ErrNotWrite
}

// PinRoot forwards a reader pin to the inner store.
func (s *ReadOnlyStore) PinRoot(ctx context.Context, ref *BlockRef) (func(), error) {
	return PinRoot(ctx, s.StoreOps, ref)
}

// OpenStage opens a writable stage on the inner store.
func (s *ReadOnlyStore) OpenStage(ctx context.Context) (StoreOps, func(), error) {
	return OpenStage(ctx, s.StoreOps)
}

// ReleaseRoots rejects the release of a stage's holds.
func (s *ReadOnlyStore) ReleaseRoots(context.Context, []*BlockRef) error {
	return tx.ErrNotWrite
}

// MarkRootsComplete rejects the completion proof.
func (s *ReadOnlyStore) MarkRootsComplete(context.Context, []*BlockRef) error {
	return tx.ErrNotWrite
}

// RootsComplete checks the inner store's completion proofs.
func (s *ReadOnlyStore) RootsComplete(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return RootsComplete(ctx, s.StoreOps, refs)
}

// HeldRoots reads which blocks the underlying store holds.
func (s *ReadOnlyStore) HeldRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return HeldRoots(ctx, s.StoreOps, refs)
}

// HoldCompleteRoots forwards a stage hold of proved roots.
func (s *ReadOnlyStore) HoldCompleteRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return HoldCompleteRoots(ctx, s.StoreOps, refs)
}

// GetStoredBlockBatch passes the batch read to the wrapped store.
func (s *ReadOnlyStore) GetStoredBlockBatch(ctx context.Context, refs []*BlockRef, fn StoredBlockFunc) error {
	return GetStoredBlockBatch(ctx, s.StoreOps, refs, fn)
}

// _ is a type assertion
var (
	_ StoreOps    = (*ReadOnlyStore)(nil)
	_ LeasedRoots = (*ReadOnlyStore)(nil)
	_ RootProofs  = (*ReadOnlyStore)(nil)
	_ KeepsBlocks = (*ReadOnlyStore)(nil)
)
