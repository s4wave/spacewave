package block

import (
	"strconv"
	"testing"
)

// sizedBlock is a block that reports a fixed decoded heap size.
type sizedBlock struct {
	Block
	// size is the reported heap size in bytes.
	size int
}

// DecodedHeapSize returns the reported size.
func (b *sizedBlock) DecodedHeapSize() int { return b.size }

// TestDecodedBlockFrontCacheBudget requires one read operation to retain at
// most the budget, to keep what it read first, and to regain the room of a
// dropped entry.
func TestDecodedBlockFrontCacheBudget(t *testing.T) {
	// Offer four times the budget.
	const size = frontCacheBudget / 8
	c := newDecodedBlockFrontCache()
	key := func(i int) decodedBlockCacheKey { return decodedBlockCacheKey{ref: RefKey{extra: strconv.Itoa(i)}} }
	for i := range 32 {
		c.store(key(i), &sizedBlock{size: size})
	}
	if len(c.entries) != 8 || c.cost != frontCacheBudget {
		t.Fatalf("cache holds %d entries of %d bytes, want 8 of %d", len(c.entries), c.cost, frontCacheBudget)
	}
	if c.lookup(key(0)) == nil || c.lookup(key(31)) != nil {
		t.Fatal("cache did not keep the entries it read first")
	}

	// Storing a key again replaces its entry and its cost.
	c.store(key(0), &sizedBlock{size: size / 2})
	if want := frontCacheBudget - size/2; c.cost != want {
		t.Fatalf("cost after a replacement = %d, want %d", c.cost, want)
	}

	// An invalidated entry makes room for another.
	c.invalidateRef(RefKey{extra: "1"})
	c.store(key(31), &sizedBlock{size: size})
	if c.lookup(key(1)) != nil || c.lookup(key(31)) == nil {
		t.Fatal("cache did not reuse the room of an invalidated entry")
	}
	c.clear()
	if len(c.entries) != 0 || c.cost != 0 {
		t.Fatalf("cleared cache holds %d entries of %d bytes", len(c.entries), c.cost)
	}
}
