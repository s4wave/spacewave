package packahead

import (
	"errors"
	"os"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// TestCarryKeepsDecodedBlocks carries a value that the decoded block cache
// holds. The cached block stays valid while the carried copy is unsynced, since
// a slower store holds the value, and is fenced once that copy is lost.
func TestCarryKeepsDecodedBlocks(t *testing.T) {
	// Hold a value in one finalized pack of a Log of copies.
	ctx := t.Context()
	var failSync atomic.Bool
	l, err := Open(ctx, t.TempDir(), Options{Copies: true, SyncData: func(f *os.File) error {
		if failSync.Load() {
			return syscall.EIO
		}
		return f.Sync()
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	ref, value := exampleBlock(t, "carried value")
	if err := l.Append(ctx, []Block{value}); err != nil {
		t.Fatal(err)
	}
	seq := finalizeOpen(t, l)

	// Cache its decoded block, which also sets its read bit, and carry it.
	cache := block.NewDecodedBlockCache()
	defer cache.Close()
	store := copiesStore{log: l}
	if _, err := readDecoded(ctx, store, cache, ref); err != nil {
		t.Fatal(err)
	}
	if n, err := l.EvictCarry(ctx, seq, 1<<20); err != nil || n != 1 {
		t.Fatalf("carried %d, err %v", n, err)
	}
	if got, err := readDecoded(ctx, store, cache, ref); err != nil || got.DecodedBlockCacheHitCount != 1 {
		t.Fatalf("read after the carry = %+v, %v", got, err)
	}

	// Lose the unsynced copy. The cached block must not outlive it here.
	failSync.Store(true)
	if err := l.Append(ctx, []Block{testBlock(t, 1, 64)}); !errors.Is(err, syscall.EIO) {
		t.Fatalf("append on a failed sync returned %v", err)
	}
	if got, err := readDecoded(ctx, store, cache, ref); !errors.Is(err, block.ErrNotFound) || got.DecodedBlockCacheHitCount != 0 {
		t.Fatalf("read after the carried copy was lost = %+v, %v", got, err)
	}
}
