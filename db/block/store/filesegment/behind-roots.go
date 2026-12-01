package block_store_filesegment

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// HoldsRoots reports whether the primary store holds roots. The linked files
// hold none: every write, and so every root, lands in the primary store.
func (b *behind) HoldsRoots() bool { return block.HoldsRoots(b.StoreOps) }

// PinRoot pins a root on the primary store.
func (b *behind) PinRoot(ctx context.Context, ref *block.BlockRef) (func(), error) {
	return block.PinRoot(ctx, b.StoreOps, ref)
}

// OpenStage opens a stage on the primary store, still read behind the files.
func (b *behind) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	staged, release, err := block.OpenStage(ctx, b.StoreOps)
	if err != nil {
		return nil, nil, err
	}
	return &behind{StoreOps: staged, files: b.files}, release, nil
}

// ReleaseRoots drops a stage's holds on the primary store.
func (b *behind) ReleaseRoots(ctx context.Context, refs []*block.BlockRef) error {
	return block.ReleaseRoots(ctx, b.StoreOps, refs)
}

// MarkRootsComplete records completion proofs in the primary store.
func (b *behind) MarkRootsComplete(ctx context.Context, roots []*block.BlockRef) error {
	return block.MarkRootsComplete(ctx, b.StoreOps, roots)
}

// RootsComplete reads completion proofs from the primary store.
func (b *behind) RootsComplete(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return block.RootsComplete(ctx, b.StoreOps, refs)
}

// HeldRoots reads which blocks the primary store holds.
func (b *behind) HeldRoots(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return block.HeldRoots(ctx, b.StoreOps, refs)
}

// HoldCompleteRoots holds proved roots under the primary store's stage.
func (b *behind) HoldCompleteRoots(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return block.HoldCompleteRoots(ctx, b.StoreOps, refs)
}

// _ is a type assertion
var (
	_ block.LeasedRoots = (*behind)(nil)
	_ block.RootProofs  = (*behind)(nil)
)
