package block_store_writeback

import (
	"context"
	"errors"

	"github.com/s4wave/spacewave/db/block"
)

// HoldsRoots reports whether the local store holds roots.
func (s *PackedStore) HoldsRoots() bool {
	return block.HoldsRoots(s.local)
}

// PinRoot forwards a reader pin to the local store. A block held in the Log
// without a local record, such as one diverted before external child lists
// existed, is landed in the local store under a stage before pinning.
func (s *PackedStore) PinRoot(ctx context.Context, ref *block.BlockRef) (func(), error) {
	// Pin on the local store first; only a missing block falls back to the Log.
	release, err := block.PinRoot(ctx, s.local, ref)
	if !errors.Is(err, block.ErrNotFound) {
		return release, err
	}

	// Read the block from the Log, keeping the local error when it is absent.
	entry, lerr := s.logEntry(ctx, ref)
	if lerr != nil {
		return nil, lerr
	}
	if entry == nil {
		return nil, err
	}

	// Land the Log block in the local store under a stage until the pin holds it.
	staged, releaseStage, err := block.OpenStage(ctx, s.local)
	if err != nil {
		return nil, err
	}
	defer releaseStage()
	if _, err := staged.PutBlockBatch(ctx, []*block.PutBatchEntry{entry}); err != nil {
		return nil, err
	}
	return block.PinRoot(ctx, s.local, ref)
}

// OpenStage opens a stage on the local store and wraps it, so staged writes
// go to the Log as every write does.
func (s *PackedStore) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	stage, release, err := block.OpenStage(ctx, s.local)
	if err != nil {
		return nil, nil, err
	}
	return &PackedStore{log: s.log, local: stage, divert: s.divert, counts: s.counts}, release, nil
}

// ReleaseRoots forwards the stage's release to the local store.
func (s *PackedStore) ReleaseRoots(ctx context.Context, refs []*block.BlockRef) error {
	return block.ReleaseRoots(ctx, s.local, refs)
}

// MarkRootsComplete forwards the durable World proof.
func (s *PackedStore) MarkRootsComplete(ctx context.Context, roots []*block.BlockRef) error {
	return block.MarkRootsComplete(ctx, s.local, roots)
}

// RootsComplete checks the local store's World proofs.
func (s *PackedStore) RootsComplete(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return block.RootsComplete(ctx, s.local, refs)
}

// HeldRoots reads which blocks the local store holds.
func (s *PackedStore) HeldRoots(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return block.HeldRoots(ctx, s.local, refs)
}

// HoldCompleteRoots holds completion proofs under the local stage.
func (s *PackedStore) HoldCompleteRoots(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return block.HoldCompleteRoots(ctx, s.local, refs)
}

// _ is a type assertion
var (
	_ block.LeasedRoots = (*PackedStore)(nil)
	_ block.RootProofs  = (*PackedStore)(nil)
)
