package s4db

import (
	"encoding/binary"
	"math/rand/v2"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// heldItems returns the items of every eviction shard by key.
func heldItems(c *blockCache) map[cacheKey]*cacheItem {
	held := make(map[cacheKey]*cacheItem)
	for i := range c.evict {
		s := &c.evict[i]
		s.mtx.Lock()
		for _, run := range s.items {
			for _, it := range run {
				held[it.key] = it
			}
		}
		s.mtx.Unlock()
	}
	return held
}

// TestBlockCacheReaders reads the cache from several goroutines while the
// test inserts past the budget and drops runs. A read takes no lock, so it
// must return the bytes stored under its key or nothing, and afterwards the
// readers' map must hold exactly the blocks the items hold, within the
// budget. Under the race detector the test also fails when a read touches
// what a writer changes under the lock.
func TestBlockCacheReaders(t *testing.T) {
	// Each block's bytes name its key.
	const runs, offs = 8, 64
	c := newBlockCache(64 << 10)
	name := func(k cacheKey) uint64 { return k.run<<32 | k.off }
	block := func(k cacheKey) []byte {
		b := make([]byte, 1<<10)
		binary.LittleEndian.PutUint64(b, name(k))
		return b
	}

	// Read every key in turn until the writer is done.
	var wrong atomic.Int64
	var wg sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for i := uint64(0); ; i++ {
				select {
				case <-done:
					return
				default:
				}
				k := cacheKey{run: i % runs, off: i / runs % offs}
				if b := c.get(k); b != nil && binary.LittleEndian.Uint64(b) != name(k) {
					wrong.Add(1)
				}
			}
		})
	}

	// Insert eight times the budget over and over, dropping a run now and
	// then.
	for i := range uint64(40000) {
		k := cacheKey{run: i % runs, off: i / runs % offs}
		c.put(k, block(k))
		if i%257 == 0 {
			c.drop(runKey{run: i / 257 % runs})
		}
	}
	close(done)
	wg.Wait()
	if n := wrong.Load(); n != 0 {
		t.Fatalf("%d reads returned another key's block", n)
	}

	// The readers' map holds the items' blocks and no other.
	held := heldItems(c)
	var blocks, bytes int64
	c.rangeBlocks(func(key cacheKey, blk *cacheBlock) {
		it := held[key]
		if it == nil || it.block != blk {
			t.Errorf("readers see run %d offset %d, which the items do not hold", key.run, key.off)
		}
		blocks++
		bytes += int64(len(blk.data))
	})
	items, st := int64(len(held)), c.stats()
	if blocks != items || bytes != st.Bytes || st.Bytes > st.BudgetBytes || blocks == 0 {
		t.Fatalf("readers see %d blocks of %d bytes, the items hold %d of %d, budget %d", blocks, bytes, items, st.Bytes, st.BudgetBytes)
	}
}

// TestBlockCacheMetaSurvivesDataScan checks that metadata blocks inserted via
// putMeta survive a sequential scan of cold data blocks that exceeds the cache
// budget.
func TestBlockCacheMetaSurvivesDataScan(t *testing.T) {
	// Pin 8 KiB of metadata inside a 64 KiB cache, then stream 256 KiB of data.
	c := newBlockCache(64 << 10)
	meta := make([]byte, 4<<10)
	mk1, mk2 := cacheKey{run: 1, off: 1}, cacheKey{run: 1, off: 2}
	c.putMeta(mk1, meta)
	c.putMeta(mk2, meta)
	for i := range uint64(64) {
		c.put(cacheKey{run: 2, off: i}, make([]byte, 4<<10))
	}
	if c.get(mk1) == nil || c.get(mk2) == nil {
		t.Fatal("cold data scan evicted metadata blocks")
	}
}

// TestSharedCacheHandles opens two files without a budget of their own, so
// both read through the process's shared cache, and checks that blocks of the
// same run ids stay apart and that closing one handle drops its blocks alone.
func TestSharedCacheHandles(t *testing.T) {
	// Fill and flush two files, reading every key back through the cache.
	opts := Options{memtable: 128 << 10}
	dir := t.TempDir()
	dbs := make([]*DB, 2)
	models := make([]model, 2)
	for i := range dbs {
		dbs[i] = openTest(t, filepath.Join(dir, strconv.Itoa(i)+".s4wave"), opts)
		models[i] = make(model)
		r := rand.New(rand.NewPCG(5, uint64(i)))
		for range 120 {
			randomCommit(t, r, dbs[i], models[i], 5000)
		}
		waitFlushed(t, dbs[i])
		models[i].check(t, dbs[i])
	}
	defer dbs[1].Close()

	// Both handles hold blocks in the one shared cache.
	held := func(db *DB) int {
		n := 0
		for k := range heldItems(db.runs.cache) {
			if k.db == db.runs.db {
				n++
			}
		}
		return n
	}
	if dbs[0].runs.cache != sharedCache() || dbs[1].runs.cache != sharedCache() {
		t.Fatal("a handle without a budget has a cache of its own")
	}
	if held(dbs[0]) == 0 || held(dbs[1]) == 0 {
		t.Fatalf("handles hold %d and %d cached blocks, want both nonzero", held(dbs[0]), held(dbs[1]))
	}

	// Closing the first drops its blocks and leaves the second's.
	if err := dbs[0].Close(); err != nil {
		t.Fatal(err)
	}
	if n := held(dbs[0]); n != 0 {
		t.Fatalf("closed handle still holds %d cached blocks", n)
	}
	if held(dbs[1]) == 0 {
		t.Fatal("closing one handle dropped the other's blocks")
	}
	models[1].check(t, dbs[1])
}

// TestBlockCacheSetBudget verifies that lowering a cache's budget evicts
// excess entries down to the new limit and leaves the reader shards consistent.
func TestBlockCacheSetBudget(t *testing.T) {
	// Fill a 64 KiB cache with 16 blocks of 4 KiB each.
	c := newBlockCache(64 << 10)
	for i := range uint64(16) {
		c.put(cacheKey{run: 1, off: i}, make([]byte, 4<<10))
	}
	if got := c.stats().Bytes; got != 64<<10 {
		t.Fatalf("filled bytes = %d, want %d", got, 64<<10)
	}

	// Lower the budget to 16 KiB and confirm held bytes and shards match it.
	c.setBudget(16 << 10)
	held := c.stats().Bytes
	if held > 16<<10 {
		t.Fatalf("bytes after shrink = %d, want <= %d", held, 16<<10)
	}
	var shardBytes int64
	c.rangeBlocks(func(_ cacheKey, blk *cacheBlock) {
		shardBytes += int64(len(blk.data))
	})
	if shardBytes != held {
		t.Fatalf("shard bytes = %d, cache bytes = %d", shardBytes, held)
	}
}

// TestBlockCacheStatsCount walks one cache through each counted event and
// checks the snapshot: lookups by class and outcome, admissions, duplicate
// and oversize refusals, promotion, unread drops to the ghost set, a ghost
// admission, and a run drop, with the held bytes equal to the admitted bytes
// less the evicted bytes.
func TestBlockCacheStatsCount(t *testing.T) {
	// Miss, admit, hit and re-admit one data block, then admit and hit one
	// metadata block and offer one block over a quarter of the budget.
	c := newBlockCache(64 << 10)
	k := cacheKey{run: 1, off: 0}
	if c.lookup(k, false) != nil {
		t.Fatal("empty cache returned a block")
	}
	c.put(k, make([]byte, 1<<10))
	if c.lookup(k, false) == nil {
		t.Fatal("admitted data block missed")
	}
	c.put(k, make([]byte, 1<<10))
	m := cacheKey{run: 1, off: 1}
	c.putMeta(m, make([]byte, 1<<10))
	if c.lookup(m, true) == nil {
		t.Fatal("admitted metadata block missed")
	}
	c.put(cacheKey{run: 1, off: 2}, make([]byte, 17<<10))

	// Stream unread data blocks past the budget: the read block is promoted
	// and the oldest unread ones drop to the ghost set. Then admit the first
	// dropped one again, straight to main.
	for i := range uint64(80) {
		c.put(cacheKey{run: 2, off: i}, make([]byte, 1<<10))
	}
	if c.get(cacheKey{run: 2, off: 0}) != nil {
		t.Fatal("oldest unread block survived the stream")
	}
	c.put(cacheKey{run: 2, off: 0}, make([]byte, 1<<10))
	c.drop(runKey{run: 1})

	// Check each counter and the byte balance.
	st := c.stats()
	if st.DataMisses != 1 || st.DataHits != 1 || st.MetaHits != 1 || st.MetaMisses != 0 {
		t.Fatalf("lookups: %+v", st)
	}
	if st.DataInserts != 82 || st.MetaInserts != 1 || st.Duplicates != 1 || st.Oversize != 1 {
		t.Fatalf("admissions: %+v", st)
	}
	if st.Promotions != 1 || st.SmallDrops == 0 || st.GhostAdmits != 1 || st.RunDrops != 2 {
		t.Fatalf("evictions: %+v", st)
	}
	if int64(st.DataInsertBytes+st.MetaInsertBytes-st.EvictedBytes) != st.Bytes || st.Bytes > st.BudgetBytes {
		t.Fatalf("byte balance: %+v", st)
	}
	entries := int64(len(heldItems(c)))
	if st.Entries != entries || st.Ghosts == 0 {
		t.Fatalf("holdings: entries %d, items %d, %+v", st.Entries, entries, st)
	}
}
