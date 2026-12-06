package s4db

import (
	"context"
	"sync"
)

// ChunkPinBarrier fences s4db chunk compaction against active kernel direct-bio
// extent maps. Per S4FSProtocol.tla, a chunk cannot be relocated while any
// extent map holds a pin on it.
type ChunkPinBarrier struct {
	mu      sync.Mutex
	gen     uint64
	pins    map[uint32]int
	waiters map[uint32]chan struct{}
}

// NewChunkPinBarrier constructs an empty chunk-pin barrier starting at
// generation 1.
func NewChunkPinBarrier() *ChunkPinBarrier {
	// Allocate maps for active chunk pin refcounts and compaction waiters.
	return &ChunkPinBarrier{
		gen:     1,
		pins:    make(map[uint32]int),
		waiters: make(map[uint32]chan struct{}),
	}
}

// Pin increments the pin count for chunkID and returns the current pin
// generation. Callers must invalidate kernel extents before calling Unpin.
func (b *ChunkPinBarrier) Pin(chunkID uint32) uint64 {
	// Hold the barrier lock while incrementing the chunk's pin refcount.
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pins[chunkID]++
	return b.gen
}

// Unpin decrements the pin count for chunkID and wakes any compactor waiting
// for the chunk to become unpinned.
func (b *ChunkPinBarrier) Unpin(chunkID uint32) {
	// Decrement the refcount and close any waiter channel once it reaches zero.
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.pins[chunkID]
	if n <= 1 {
		delete(b.pins, chunkID)
		b.gen++
		if ch, ok := b.waiters[chunkID]; ok {
			close(ch)
			delete(b.waiters, chunkID)
		}
		return
	}
	b.pins[chunkID] = n - 1
}

// IsPinned reports whether chunkID currently has at least one active pin.
func (b *ChunkPinBarrier) IsPinned(chunkID uint32) bool {
	// Read the pin count under the barrier lock.
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pins[chunkID] > 0
}

// Generation returns the monotonically increasing pin-barrier generation.
func (b *ChunkPinBarrier) Generation() uint64 {
	// Return the current generation under the barrier lock.
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gen
}

// WaitUnpinned blocks until chunkID has no active pins or ctx is canceled,
// preventing chunk compaction while s4fs.ko holds an extent map to it.
func (b *ChunkPinBarrier) WaitUnpinned(ctx context.Context, chunkID uint32) error {
	// Loop until the chunk is unpinned or ctx ends.
	for {
		b.mu.Lock()
		if b.pins[chunkID] == 0 {
			b.mu.Unlock()
			return nil
		}
		ch, ok := b.waiters[chunkID]
		if !ok {
			ch = make(chan struct{})
			b.waiters[chunkID] = ch
		}
		b.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
