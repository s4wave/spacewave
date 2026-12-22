package block

import "context"

// LeasedRoots holds a store's leased roots: a reader's pin on a root it reads,
// and a stage holding what a writer outside any named root builds. Each is a
// named root whose lease the store renews while the holding process lives, so
// a process that dies releases its pins and stages by silence. The named roots
// themselves are RootOps, and completion proofs are RootProofs.
type LeasedRoots interface {
	// HoldsRoots reports whether the store holds roots. The other methods
	// require HoldsRoots to report true.
	HoldsRoots() bool
	// PinRoot holds a root until the returned release is called.
	PinRoot(context.Context, *BlockRef) (func(), error)
	// OpenStage returns a store whose writes a new stage holds until release.
	OpenStage(context.Context) (StoreOps, func(), error)
	// ReleaseRoots drops the stage's holds on roots, on a store OpenStage
	// returned.
	ReleaseRoots(context.Context, []*BlockRef) error
}

// HoldsRoots reports whether a store holds roots, pins and stages. A store
// that holds none never frees a block by liveness.
func HoldsRoots(store StoreOps) bool {
	r, ok := store.(LeasedRoots)
	return ok && r.HoldsRoots()
}

// PinRoot holds a root until release. The caller must already hold a named
// root, pin or stage that reaches the root while it takes the pin.
func PinRoot(ctx context.Context, store StoreOps, ref *BlockRef) (func(), error) {
	if ref.GetEmpty() || !HoldsRoots(store) {
		return func() {}, nil
	}
	return store.(LeasedRoots).PinRoot(ctx, ref)
}

// memoryPinKey marks a context whose pins hold only blocks kept in memory.
type memoryPinKey struct{}

// WithMemoryPin marks the pins taken with ctx as memory pins. A memory pin on
// a root a store keeps in memory, as PendingStore does, keeps the blocks the
// root reaches readable until the store holds them or the pin is released, and
// writes nothing. It holds no stored block, so once nothing else holds one the
// collector may free it. A caller takes one to compare a root with a later one
// and reads everything again when a block is gone. A store that keeps no
// blocks in memory takes an ordinary pin, and one that holds no roots takes
// none.
func WithMemoryPin(ctx context.Context) context.Context {
	return context.WithValue(ctx, memoryPinKey{}, true)
}

// memoryPin reports whether ctx carries WithMemoryPin.
func memoryPin(ctx context.Context) bool {
	memory, _ := ctx.Value(memoryPinKey{}).(bool)
	return memory
}

// OpenStage returns a store whose writes the stage holds, and the stage's
// release. The stage holds each block until a parent written outside the stage
// references it. After the release, the collector frees every block no other
// holder keeps. Hold the stage until the transaction that references the
// stage's roots returns. A store that holds no roots returns itself and a
// no-op release.
func OpenStage(ctx context.Context, store StoreOps) (StoreOps, func(), error) {
	if !HoldsRoots(store) {
		return store, func() {}, nil
	}
	return store.(LeasedRoots).OpenStage(ctx)
}

// ReleaseRoots drops the stage's holds on roots the caller wrote through a
// store OpenStage returned. Each root then survives only through another
// block's reference, a named root, or a pin.
func ReleaseRoots(ctx context.Context, store StoreOps, refs []*BlockRef) error {
	if len(refs) == 0 || !HoldsRoots(store) {
		return nil
	}
	return store.(LeasedRoots).ReleaseRoots(ctx, refs)
}

// StageHolds is the part of a store OpenStage returned that reads which
// blocks its stage holds.
type StageHolds interface {
	// StageRoots returns the blocks the stage holds now: the tops of the
	// trees written or held through it that nothing written through it
	// references. A released stage holds none.
	StageRoots(context.Context) ([]*BlockRef, error)
}

// StageRoots returns the blocks the stage of a store OpenStage returned holds
// now, such as for a reclaim fence answer that must list every holder of a
// Space's blocks. A store that holds no roots holds nothing under a stage and
// returns none. One that holds roots without StageHolds returns
// ErrHeldUnknown.
func StageRoots(ctx context.Context, stage StoreOps) ([]*BlockRef, error) {
	if !HoldsRoots(stage) {
		return nil, nil
	}
	s, ok := stage.(StageHolds)
	if !ok {
		return nil, ErrHeldUnknown
	}
	return s.StageRoots(ctx)
}
