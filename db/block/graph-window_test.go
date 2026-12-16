package block_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// windowStore is a graphTestStore that counts its batch reads and the bytes
// it delivered that the walk has not yet taken, like a store that reads a batch
// in range reads.
type windowStore struct {
	*graphTestStore

	wmu sync.Mutex
	// batches counts GetStoredBlockBatch calls.
	batches int
	// outstanding is the bytes delivered and not yet taken, and peak the most.
	outstanding, peak int
}

// GetStoredBlockBatch reads the batch and counts the bytes of each block.
func (s *windowStore) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	// Count the batch.
	s.wmu.Lock()
	s.batches++
	s.wmu.Unlock()

	// Read it, counting each delivered block until the walk takes it.
	return block.GetStoredBlockEach(ctx, s.graphTestStore, refs, func(i int, stored *block.StoredBlock, err error) error {
		if stored != nil {
			s.wmu.Lock()
			s.outstanding += len(stored.Data)
			s.peak = max(s.peak, s.outstanding)
			s.wmu.Unlock()
		}
		return fn(i, stored, err)
	})
}

// take counts a block the walk took.
func (s *windowStore) take(stored *block.StoredBlock) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.outstanding -= len(stored.Data)
}

// padded returns the name padded to size bytes, so blocks of one size differ.
func padded(name string, size int) string {
	return fmt.Sprintf("%-*s", size, name)
}

// smallLeafGraph returns a root over 200 inner blocks of 100 leaves each, every
// block 64 bytes.
func smallLeafGraph(t *testing.T, src *windowStore) (*block.BlockRef, int) {
	t.Helper()

	// Build 200 inner blocks of 100 leaves each.
	var inner []*block.BlockRef
	for i := range 200 {
		var leaves []*block.BlockRef
		for j := range 100 {
			leaves = append(leaves, src.put(t, padded(fmt.Sprintf("leaf %d %d", i, j), 64)))
		}
		inner = append(inner, src.put(t, padded(fmt.Sprintf("inner %d", i), 64), leaves...))
	}

	// Join them under a root.
	return src.put(t, padded("root", 64), inner...), 1 + 200 + 200*100
}

// TestWalkGraphWindowFillsWithSmallLeaves checks that a walk of small leaves
// reads them in far fewer batches than the 512 block window did, and that a
// smaller byte budget makes it read more batches and hold fewer bytes.
func TestWalkGraphWindowFillsWithSmallLeaves(t *testing.T) {
	// Walk the graph with the default budget.
	ctx := t.Context()
	src := &windowStore{graphTestStore: newGraphTestStore()}
	root, blocks := smallLeafGraph(t, src)
	walked := 0
	err := block.WalkGraph(ctx, src, []*block.BlockRef{root}, 0, func(_ *block.BlockRef, stored *block.StoredBlock) error {
		walked++
		src.take(stored)
		return nil
	})
	if err != nil || walked != blocks {
		t.Fatalf("walk visited %d of %d blocks: %v", walked, blocks, err)
	}

	// A 512 block window needs at least blocks/128 batches of its quarter.
	wide := src.batches
	t.Logf("%d blocks read in %d batches, %d bytes held at most", blocks, wide, src.peak)
	if old := blocks / 128; wide > old/4 {
		t.Fatalf("walk read in %d batches, want at most a quarter of the %d the 512 block window needs", wide, old)
	}

	// Walk it again under a budget of 64 KiB, which holds about 1000 leaves.
	const budget = 64 << 10
	src.batches, src.peak = 0, 0
	walked = 0
	err = block.WalkGraphHeld(ctx, src, []*block.BlockRef{root}, 0, budget, func(_ *block.BlockRef, stored *block.StoredBlock) error {
		walked++
		src.take(stored)
		return nil
	})
	if err != nil || walked != blocks {
		t.Fatalf("budgeted walk visited %d of %d blocks: %v", walked, blocks, err)
	}
	t.Logf("under %d bytes: %d batches, %d bytes held at most", budget, src.batches, src.peak)
	if src.batches <= wide {
		t.Fatalf("budgeted walk read in %d batches, want more than the %d of the default budget", src.batches, wide)
	}
	if src.peak > budget+budget/4 {
		t.Fatalf("budgeted walk held %d bytes at most, over the budget of %d", src.peak, budget)
	}
}

// TestWalkGraphHeldBoundsLargeBlocks checks that a walk of large blocks holds
// about the byte budget, whatever the window in blocks, and still visits every
// block.
func TestWalkGraphHeldBoundsLargeBlocks(t *testing.T) {
	// Walk 64 roots of 64 KiB under a budget of 512 KiB.
	const size, budget = 64 << 10, 512 << 10
	src := &windowStore{graphTestStore: newGraphTestStore()}
	var roots []*block.BlockRef
	for i := range 64 {
		roots = append(roots, src.put(t, padded(fmt.Sprintf("big %d", i), size)))
	}
	walked := 0
	err := block.WalkGraphHeld(t.Context(), src, roots, 0, budget, func(_ *block.BlockRef, stored *block.StoredBlock) error {
		walked++
		src.take(stored)
		return nil
	})
	if err != nil || walked != len(roots) {
		t.Fatalf("walk visited %d of %d blocks: %v", walked, len(roots), err)
	}

	// The held bytes stayed within the budget plus the batches in flight, far
	// under the 4 MiB the roots hold.
	t.Logf("%d bytes held at most under a budget of %d", src.peak, budget)
	if src.peak > budget+8*size {
		t.Fatalf("walk held %d bytes at most, over the budget of %d", src.peak, budget)
	}
}

// TestGraphWindowReadsBlocksLargerThanBudget checks that a walk and a copy
// whose every block is larger than the byte budget finish: a batch starts when
// none is in flight, even while the copy holds ancestors that wait on it.
func TestGraphWindowReadsBlocksLargerThanBudget(t *testing.T) {
	// Build a chain of 1 MiB blocks, each over a leaf and the next block.
	const size = 1 << 20
	src := &windowStore{graphTestStore: newGraphTestStore()}
	var next *block.BlockRef
	for i := range 5 {
		refs := []*block.BlockRef{src.put(t, padded(fmt.Sprintf("leaf %d", i), size))}
		if next != nil {
			refs = append(refs, next)
		}
		next = src.put(t, padded(fmt.Sprintf("link %d", i), size), refs...)
	}
	const blocks = 10

	// Walk it, then copy it, under a budget of 1 KiB, bounding a stall.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	walked := 0
	err := block.WalkGraphHeld(ctx, src, []*block.BlockRef{next}, 0, 1<<10, func(_ *block.BlockRef, stored *block.StoredBlock) error {
		walked++
		src.take(stored)
		return nil
	})
	if err != nil || walked != blocks {
		t.Fatalf("walk visited %d of %d blocks: %v", walked, blocks, err)
	}
	dst := newGraphTestStore()
	err = block.CopyGraph(ctx, src, dst, next, &block.GraphCopyOptions{MaxHeldBytes: 1 << 10})
	if err != nil || len(dst.puts) != blocks {
		t.Fatalf("copy wrote %d of %d blocks: %v", len(dst.puts), blocks, err)
	}
}

// TestGraphWindowKeepsPeerReadsCapped checks that a walk and a copy over a store
// that reads one block at a time keep at most four batches of 128 reads in
// flight, the 512 reads they always kept, though a batch holds thousands of
// small leaves.
func TestGraphWindowKeepsPeerReadsCapped(t *testing.T) {
	// Build a root over 6000 leaves on a store whose reads take time.
	src := newGraphTestStore()
	var leaves []*block.BlockRef
	for i := range 6000 {
		leaves = append(leaves, src.put(t, fmt.Sprintf("leaf %d", i)))
	}
	root := src.put(t, "root", leaves...)
	src.delay = 200 * time.Microsecond

	// Walk then copy it.
	walked := 0
	err := block.WalkGraph(t.Context(), src, []*block.BlockRef{root}, 0, func(*block.BlockRef, *block.StoredBlock) error {
		walked++
		return nil
	})
	if err != nil || walked != 6001 {
		t.Fatalf("walk visited %d blocks: %v", walked, err)
	}
	if src.peak > block.DefaultGraphCopyReads || src.peak <= block.DefaultGraphCopyReads/4 {
		t.Fatalf("walk kept %d single reads in flight, want more than 128 and at most %d", src.peak, block.DefaultGraphCopyReads)
	}
	src.peak = 0
	if err := block.CopyGraph(t.Context(), src, newGraphTestStore(), root, nil); err != nil {
		t.Fatal(err)
	}
	if src.peak > block.DefaultGraphCopyReads || src.peak <= block.DefaultGraphCopyReads/4 {
		t.Fatalf("copy kept %d single reads in flight, want more than 128 and at most %d", src.peak, block.DefaultGraphCopyReads)
	}
}
