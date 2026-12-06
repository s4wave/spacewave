package s4db

import (
	"context"
	"testing"
	"time"
)

// TestChunkPinBarrierFencesCompaction verifies that WaitUnpinned blocks while a
// chunk is pinned and unblocks immediately once the last pin is released.
func TestChunkPinBarrierFencesCompaction(t *testing.T) {
	// Pin chunk 7 twice and verify IsPinned and generation semantics.
	b := NewChunkPinBarrier()
	gen1 := b.Pin(7)
	if gen1 == 0 || !b.IsPinned(7) {
		t.Fatalf("expected chunk 7 pinned at gen >= 1, got gen=%d", gen1)
	}
	b.Pin(7)

	// Start a compactor waiting for chunk 7 to unpin.
	unpinned := make(chan error, 1)
	go func() {
		unpinned <- b.WaitUnpinned(context.Background(), 7)
	}()

	// Releasing only the first pin must keep compaction fenced.
	b.Unpin(7)
	select {
	case err := <-unpinned:
		t.Fatalf("WaitUnpinned returned while second pin active: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	// Releasing the final pin must bump the generation and unblock compaction.
	b.Unpin(7)
	if err := <-unpinned; err != nil {
		t.Fatalf("WaitUnpinned failed after final unpin: %v", err)
	}
	if b.IsPinned(7) || b.Generation() <= gen1 {
		t.Fatalf("expected unpinned chunk 7 and bumped gen, got pinned=%v gen=%d", b.IsPinned(7), b.Generation())
	}
}
