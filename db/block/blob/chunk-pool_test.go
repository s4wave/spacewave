package blob

import (
	"bytes"
	"sync"
	"testing"
)

// TestChunkPoolLRUForgetAndClear verifies ChunkPool byte limits, LRU eviction,
// oversized bypass, owner Forget, Clear, and concurrent safety.
func TestChunkPoolLRUForgetAndClear(t *testing.T) {
	// Create a 10-byte pool and insert two 4-byte chunks across two owners.
	p := NewChunkPool(10)
	c1 := []byte("aaaa")
	c2 := []byte("bbbb")
	p.Put(1, 0, c1)
	p.Put(2, 0, c2)
	if p.Size() != 8 {
		t.Fatalf("size = %d, want 8", p.Size())
	}

	// Oversized chunks must bypass without displacing existing entries.
	p.Put(3, 0, bytes.Repeat([]byte("z"), 12))
	if p.Size() != 8 {
		t.Fatalf("oversized chunk modified size = %d", p.Size())
	}

	// Access (1, 0) to promote it, then insert (3, 0) to evict (2, 0).
	if got, ok := p.Get(1, 0); !ok || !bytes.Equal(got, c1) {
		t.Fatalf("Get(1,0) = (%q, %v)", got, ok)
	}
	c3 := []byte("cccc")
	p.Put(3, 0, c3)
	if _, ok := p.Get(2, 0); ok {
		t.Fatal("expected LRU entry (2,0) to be evicted")
	}
	if _, ok := p.Get(1, 0); !ok {
		t.Fatal("expected MRU entry (1,0) to remain")
	}
	if p.Size() > 10 {
		t.Fatalf("pool exceeded limit: size=%d", p.Size())
	}

	// Forget drops only the named owner's entries.
	p.Forget(1)
	if _, ok := p.Get(1, 0); ok {
		t.Fatal("Forget(1) did not remove (1,0)")
	}
	if _, ok := p.Get(3, 0); !ok {
		t.Fatal("Forget(1) removed unrelated owner (3,0)")
	}

	// Concurrent Get/Put/Forget must remain race-free and within budget.
	var wg sync.WaitGroup
	for g := range 4 {
		owner := uint64(g + 10)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				p.Put(owner, i%4, []byte("xxxx"))
				_, _ = p.Get(owner, i%4)
				if i%10 == 0 {
					p.Forget(owner)
				}
			}
		}()
	}
	wg.Wait()
	if p.Size() > 10 {
		t.Fatalf("concurrent pool exceeded limit: size=%d", p.Size())
	}

	// Clear releases every entry and disables further retention.
	p.Clear()
	if p.Size() != 0 {
		t.Fatalf("size after Clear = %d, want 0", p.Size())
	}
	p.Put(99, 0, []byte("aaaa"))
	if p.Size() != 0 {
		t.Fatalf("Put after Clear retained %d bytes", p.Size())
	}
}
