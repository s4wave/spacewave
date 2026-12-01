package block

import "context"

// ForwardRoots is the StoreOps a store wrapper embeds so the roots, pins,
// stages and completion proofs it carries reach the store it wraps, which
// holds them. A wrapper that embeds a bare StoreOps hides them: HoldsRoots
// then reports false, and every root move through the wrapper is refused.
//
// The wrapper implements OpenStage itself, wrapping the stage the inner store
// opens, since only the wrapper can rebuild itself around it. It asserts
// LeasedRoots, so a wrapper that leaves OpenStage out fails to build instead
// of dropping its roots.
type ForwardRoots struct {
	// StoreOps is the wrapped store, which holds the roots.
	StoreOps
}

// GetStoredBlockBatch passes the batch read to the wrapped store.
func (f ForwardRoots) GetStoredBlockBatch(ctx context.Context, refs []*BlockRef, fn StoredBlockFunc) error {
	return GetStoredBlockBatch(ctx, f.StoreOps, refs, fn)
}

// HoldsRoots reports whether the wrapped store holds roots.
func (f ForwardRoots) HoldsRoots() bool { return HoldsRoots(f.StoreOps) }

// PinRoot pins a root on the wrapped store.
func (f ForwardRoots) PinRoot(ctx context.Context, ref *BlockRef) (func(), error) {
	return PinRoot(ctx, f.StoreOps, ref)
}

// ReleaseRoots drops a stage's holds on the wrapped store.
func (f ForwardRoots) ReleaseRoots(ctx context.Context, refs []*BlockRef) error {
	return ReleaseRoots(ctx, f.StoreOps, refs)
}

// MarkRootsComplete records completion proofs in the wrapped store.
func (f ForwardRoots) MarkRootsComplete(ctx context.Context, roots []*BlockRef) error {
	return MarkRootsComplete(ctx, f.StoreOps, roots)
}

// RootsComplete reads completion proofs from the wrapped store.
func (f ForwardRoots) RootsComplete(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return RootsComplete(ctx, f.StoreOps, refs)
}

// HeldRoots reads which blocks the wrapped store holds.
func (f ForwardRoots) HeldRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return HeldRoots(ctx, f.StoreOps, refs)
}

// HoldCompleteRoots holds proved roots under the wrapped store's stage.
func (f ForwardRoots) HoldCompleteRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return HoldCompleteRoots(ctx, f.StoreOps, refs)
}

// StageRoots reads the blocks the wrapped store's stage holds.
func (f ForwardRoots) StageRoots(ctx context.Context) ([]*BlockRef, error) {
	return StageRoots(ctx, f.StoreOps)
}

// _ is a type assertion
var (
	_ RootProofs = ForwardRoots{}
	_ StageHolds = ForwardRoots{}
)
