package block_store_fillcache

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	"github.com/s4wave/spacewave/db/packfile"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// packs stands in for the durable store: an in-memory store of blocks with
// known refs, or unknown refs when refsUnknown is set, that counts the reads it
// serves.
type packs struct {
	block.StoreOps
	// reads counts the block reads.
	reads atomic.Int64
	// refsUnknown serves every block with its refs unknown, as a pack holds a
	// block written without them.
	refsUnknown bool
}

// newPacks returns an empty durable store stand-in.
func newPacks() *packs {
	return &packs{StoreOps: block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)}
}

// GetStoredBlock counts the read and serves the block as a leaf with known
// refs, or with unknown refs when refsUnknown is set.
func (p *packs) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	p.reads.Add(1)
	stored, err := block.GetBlockWithoutRefs(ctx, p.StoreOps, ref)
	if stored != nil {
		stored.RefsSource = block.AssertedIf(!p.refsUnknown)
	}
	return stored, err
}

// openTest opens a cache in dir with a size bound, waits for its packs to load,
// and closes it when the test ends.
func openTest(t *testing.T, dir string, limit int64) *Cache {
	t.Helper()
	c, err := Open(t.Context(), logrus.NewEntry(logrus.New()), dir, Options{LimitBytes: limit})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := c.packs.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	return c
}

// testBlocks puts n blocks of 16 KiB in a new durable store and returns it with
// their refs.
func testBlocks(t *testing.T, n int) (*packs, []*block.BlockRef) {
	t.Helper()
	src := newPacks()
	refs := make([]*block.BlockRef, 0, n)
	for i := range n {
		ref, _, err := src.PutBlock(t.Context(), bytes.Repeat([]byte{byte(i), byte(i >> 8)}, 8<<10), &block.PutOpts{})
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	return src, refs
}

// fillRead reads ref through c's view, then src, as a placed store reads, and
// waits for the writer.
func fillRead(t *testing.T, c *Cache, src *packs, ref *block.BlockRef) {
	t.Helper()
	reads := block_store.NewStoreReadThrough(c.View, c.Reads(func() block.StoreOps { return src }), nil)
	data, found, err := reads.GetBlock(t.Context(), ref)
	if err != nil || !found || len(data) != 16<<10 {
		t.Fatalf("read = %d bytes, %v, %v", len(data), found, err)
	}
	wait(t, c)
}

// wait waits until the cache's writer is idle.
func wait(t *testing.T, c *Cache) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestCacheServesFillsAfterReopen fills a cache from the durable store, closes
// it as a restart would, and checks that the reopened cache serves each block
// with its refs without reading the durable store, while a block it never
// took reads as a miss.
func TestCacheServesFillsAfterReopen(t *testing.T) {
	// Fill three of four blocks.
	dir := t.TempDir()
	c := openTest(t, dir, 1<<30)
	src, refs := testBlocks(t, 4)
	for _, ref := range refs[:3] {
		fillRead(t, c, src, ref)
	}
	if counts := c.Counts(); counts.Written != 3 || counts.Misses != 3 {
		t.Fatalf("counts after the fills = %+v, want 3 written and 3 misses", counts)
	}
	c.Close()

	// The reopened cache serves the three from its packs alone.
	c = openTest(t, dir, 1<<30)
	src.reads.Store(0)
	for i, ref := range refs {
		stored, err := c.View().GetStoredBlock(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			if stored != nil {
				t.Fatal("the reopened cache served a block it never took")
			}
			continue
		}
		if stored == nil || len(stored.Data) != 16<<10 || !stored.RefsSource.Recorded() {
			t.Fatalf("block %d after reopen = %+v, want its data with known refs", i, stored)
		}
	}
	if n := src.reads.Load(); n != 0 {
		t.Fatalf("the reopened cache read the durable store %d times", n)
	}
}

// TestCacheFillsBlocksWithUnknownRefs reads a block the durable store serves
// with its refs unknown, as most pack blocks are: the read fills the cache,
// the next read is served from it without touching the durable store, and the
// cached block still reports its refs unknown.
func TestCacheFillsBlocksWithUnknownRefs(t *testing.T) {
	// Put a block in a durable store that serves it with unknown refs.
	src, refs := testBlocks(t, 1)
	src.refsUnknown = true
	ref := refs[0]

	// Read the block through the cache and wait for its fill.
	c := openTest(t, t.TempDir(), 1<<30)
	fillRead(t, c, src, ref)

	// Read it again: the cache serves it, with its refs still unknown.
	before := src.reads.Load()
	stored, err := c.View().GetStoredBlock(t.Context(), ref)
	if err != nil || stored == nil || len(stored.Data) != 16<<10 {
		t.Fatalf("second read = %v, %v", stored, err)
	}
	if n := src.reads.Load() - before; n != 0 {
		t.Fatalf("second read touched the durable store %d times, want 0", n)
	}
	if stored.RefsSource.Recorded() {
		t.Fatal("the cached block reports its refs known")
	}
}

// TestCacheReplacesDamagedCopy damages a cached block on disk and checks that
// the read that finds the damage falls through and refills the block, so the
// next read is served by the cache again.
func TestCacheReplacesDamagedCopy(t *testing.T) {
	// Fill one block, then reopen twice so its pack is finalized on disk.
	dir := t.TempDir()
	src, refs := testBlocks(t, 2)
	ref := refs[1]
	c := openTest(t, dir, 1<<30)
	fillRead(t, c, src, ref)
	c.Close()
	openTest(t, dir, 1<<30).Close()

	// Flip one byte of the block's data in its pack file.
	files, err := filepath.Glob(filepath.Join(dir, packsDir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	var damaged int
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		at := bytes.Index(data, bytes.Repeat([]byte{1, 0}, 1<<10))
		if at < 0 {
			continue
		}
		data[at] ^= 0xff
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		damaged++
	}
	if damaged != 1 {
		t.Fatalf("damaged %d of %d pack files, want 1", damaged, len(files))
	}

	// The first read finds the damage, reads the durable store and refills.
	c = openTest(t, dir, 1<<30)
	if !c.packs.Has(packfile.BlockKey(ref.GetHash())) {
		t.Fatal("the reopened cache does not hold the damaged copy")
	}
	fillRead(t, c, src, ref)

	// The second read is served by the cache.
	before := src.reads.Load()
	fillRead(t, c, src, ref)
	if n := src.reads.Load() - before; n != 0 {
		t.Fatalf("the read after the refill touched the durable store %d times, want 0", n)
	}
}
