package s4db

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// checkShards checks, on a cache no one is using, that every item sits in the
// eviction shard its key hashes to, that each shard's byte counts match its
// items and stay within its budget, that the reader maps hold exactly the items'
// blocks, and that the stats sum to the same.
func checkShards(t *testing.T, c *blockCache) {
	// Recount each shard from its items.
	t.Helper()
	var total, entries int64
	for i := range c.evict {
		s := &c.evict[i]
		var held, small, values int64
		for _, run := range s.items {
			for _, it := range run {
				if want := it.key.evictHash() & c.mask.Load(); want != uint64(i) {
					t.Errorf("shard %d holds a key of shard %d", i, want)
				}
				n := cacheEntryBytes(it.key, it.block.data)
				held += n
				if it.key.run&valueChunkRunBit != 0 {
					values += n
				} else if it.small {
					small += n
				}
				entries++
			}
		}
		if held != s.bytes || small != s.smallBytes || values != s.valueBytes || held > s.budget || values > s.budget/4 {
			t.Errorf("shard %d counts %d bytes, %d small, %d values, holds %d, %d, %d of budget %d",
				i, s.bytes, s.smallBytes, s.valueBytes, held, small, values, s.budget)
		}
		if len(s.ghost) > s.ghostMax || len(s.valueGhost) > s.valueGhostMax {
			t.Errorf("shard %d remembers %d and %d ghosts of %d and %d", i, len(s.ghost), len(s.valueGhost), s.ghostMax, s.valueGhostMax)
		}
		total += held
	}

	// Compare the reader maps and the stats with the items.
	items := heldItems(c)
	c.rangeBlocks(func(k cacheKey, b *cacheBlock) {
		if it := items[k]; it == nil || it.block != b {
			t.Errorf("readers see %+v, which no shard holds", k)
		}
	})
	if st := c.stats(); st.Entries != entries || st.Bytes != total || st.Bytes > st.BudgetBytes {
		t.Errorf("stats report %d entries of %d bytes in %d, the shards hold %d of %d", st.Entries, st.Bytes, st.BudgetBytes, entries, total)
	}
}

// fillShards puts n blocks of 4 KiB and n values of 2 KiB in each of the given
// runs of handle db.
func fillShards(c *blockCache, db uint64, runs, n int) {
	for r := range uint64(runs) {
		for i := range uint64(n) {
			c.put(cacheKey{db: db, run: r, off: i * 16 << 10}, make([]byte, 4<<10))
			c.putValue(cacheKey{db: db, run: valueChunkRunBit | r, off: i * 512}, make([]byte, 2<<10), 0)
		}
	}
}

// TestEvictShardCount checks how many shards a budget is divided into, and that
// keys at the regular offsets of blocks and values spread evenly over them.
func TestEvictShardCount(t *testing.T) {
	// Divide budgets from a test's to the default.
	for budget, want := range map[int64]int{
		1: 1, 8 << 20: 1, 16 << 20: 2, 64 << 20: 8, 144 << 20: 16, 256 << 20: 32, 512 << 20: 32,
	} {
		if got := evictShardCount(budget); got != want {
			t.Errorf("budget %d uses %d shards, want %d", budget, got, want)
		}
	}

	// Count the shard of each of 32000 keys at each stride.
	for _, stride := range []uint64{1, 512, 4 << 10, 16 << 10, 1 << 20} {
		var counts [evictShards]int
		for i := range uint64(32000) {
			counts[cacheKey{db: 3, run: 7, off: i * stride}.evictHash()%evictShards]++
		}
		if low, high := slices.Min(counts[:]), slices.Max(counts[:]); low < 800 || high > 1200 {
			t.Errorf("stride %d puts between %d and %d keys in a shard, want near 1000", stride, low, high)
		}
	}
}

// TestBlockCacheShardedDrops fills a cache of 32 shards with the blocks and
// values of two handles and checks that dropping a run, a tail of value chunks
// and a handle reaches every shard and leaves the rest alone.
func TestBlockCacheShardedDrops(t *testing.T) {
	// Fill every shard within the budget.
	const runs, n = 4, 512
	c := newBlockCache(512 << 20)
	fillShards(c, 1, runs, n)
	fillShards(c, 2, runs, n)
	for i := range c.evict {
		if len(c.evict[i].items) != 4*runs {
			t.Fatalf("shard %d holds %d runs, want %d", i, len(c.evict[i].items), 4*runs)
		}
	}
	count := func(match func(cacheKey) bool) int {
		held := 0
		for k := range heldItems(c) {
			if match(k) {
				held++
			}
		}
		return held
	}
	checkShards(t, c)

	// Drop one run.
	c.drop(runKey{db: 1, run: 2})
	if got := count(func(k cacheKey) bool { return k.db == 1 && k.run == 2 }); got != 0 {
		t.Fatalf("dropped run holds %d blocks", got)
	}
	if got := len(heldItems(c)); got != (4*runs-1)*n {
		t.Fatalf("dropping one run left %d entries, want %d", got, (4*runs-1)*n)
	}
	checkShards(t, c)

	// Drop the value chunks from 1 up, leaving chunk 0 and the runs.
	c.dropValueChunksFrom(1, 1)
	if got := count(func(k cacheKey) bool { return k.db == 1 }); got != runs*n {
		t.Fatalf("truncated handle holds %d entries, want %d", got, runs*n)
	}
	checkShards(t, c)

	// Drop the handle, leaving the other whole.
	c.dropDB(1)
	if got := count(func(k cacheKey) bool { return k.db == 1 }); got != 0 {
		t.Fatalf("dropped handle holds %d entries", got)
	}
	if got := count(func(k cacheKey) bool { return k.db == 2 }); got != 2*runs*n {
		t.Fatalf("other handle holds %d entries, want %d", got, 2*runs*n)
	}
	checkShards(t, c)
	if st := c.stats(); st.RunDrops != 2*runs*n || int64(st.DataInsertBytes-st.EvictedBytes) != st.Bytes-valueEntryOverhead*runs*n {
		t.Fatalf("stats after drops: %+v", st)
	}
}

// TestBlockCacheReshard changes the budget across shard counts and checks that
// the cache keeps its blocks while the count stands, empties when it changes,
// and works in every division.
func TestBlockCacheReshard(t *testing.T) {
	// Keep the blocks of 32 shards.
	c := newBlockCache(512 << 20)
	fillShards(c, 1, 2, 256)
	c.setBudget(256 << 20)
	if got := c.stats().Entries; got != 1024 {
		t.Fatalf("halving the budget within 32 shards left %d of 1024 entries", got)
	}

	// Pass through smaller and larger divisions.
	for _, budget := range []int64{64 << 20, 3 << 20, 16 << 20, 512 << 20} {
		c.setBudget(budget)
		if st := c.stats(); st.Entries != 0 || st.Bytes != 0 || st.BudgetBytes != budget {
			t.Fatalf("budget %d: %+v", budget, st)
		}
		fillShards(c, 1, 2, 256)
		if c.stats().Entries == 0 {
			t.Fatalf("budget %d admits nothing", budget)
		}
		checkShards(t, c)
	}
}

// TestBlockCacheShardedValues checks that a divided cache still copies what it
// is given, and admits a value of the largest size on its second touch at every
// division.
func TestBlockCacheShardedValues(t *testing.T) {
	for _, budget := range []int64{32 << 20, 64 << 20, 144 << 20, 512 << 20} {
		// Admit a small value at once and change the caller's bytes.
		c := newBlockCache(budget)
		k := cacheKey{db: 1, run: valueChunkRunBit | 1, off: 512}
		val := bytes.Repeat([]byte("v"), 4<<10)
		c.putValue(k, val, 9)
		val[0] = 'x'
		if got := c.getChecked(k, 4<<10, 9); got == nil || got[0] != 'v' {
			t.Fatalf("budget %d: caller's write reached the cache or the value is missing", budget)
		}

		// Admit the largest value on its second touch, and refuse one larger.
		big := cacheKey{db: 1, run: valueChunkRunBit | 2, off: 512}
		c.putValue(big, make([]byte, maxCachedValueBytes), 9)
		if c.getChecked(big, maxCachedValueBytes, 9) != nil {
			t.Fatalf("budget %d: large value admitted on first touch", budget)
		}
		c.putValue(big, make([]byte, maxCachedValueBytes), 9)
		if c.getChecked(big, maxCachedValueBytes, 9) == nil {
			t.Fatalf("budget %d: large value refused on second touch", budget)
		}
		over := cacheKey{db: 1, run: valueChunkRunBit | 3, off: 512}
		c.putValue(over, make([]byte, maxCachedValueBytes+1), 9)
		c.putValue(over, make([]byte, maxCachedValueBytes+1), 9)
		if c.getChecked(over, maxCachedValueBytes+1, 9) != nil {
			t.Fatalf("budget %d: value over the limit admitted", budget)
		}
		checkShards(t, c)
	}
}

// TestBlockCacheShardedRace runs inserts, reads, run and handle drops, budget
// changes that divide the cache anew, and stats together. No read may return
// another key's bytes, and the shards must agree with the readers afterwards.
func TestBlockCacheShardedRace(t *testing.T) {
	// Fill in 1 KiB blocks that name their key, reusing the value buffer to
	// catch a cached alias of it.
	c := newBlockCacheShards(1<<20, evictShards)
	name := func(k cacheKey) uint64 { return k.evictHash() }
	var wrong, hits atomic.Int64
	var wg sync.WaitGroup
	for w := range uint64(8) {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(1, w))
			val := make([]byte, 1<<10)
			for range 20000 {
				k := cacheKey{db: r.Uint64N(2), run: r.Uint64N(8), off: r.Uint64N(256) * 512}
				if r.Uint64N(2) == 0 {
					k.run |= valueChunkRunBit
				}
				if b := c.get(k); b != nil {
					hits.Add(1)
					if binary.LittleEndian.Uint64(b) != name(k) {
						wrong.Add(1)
					}
					continue
				}
				binary.LittleEndian.PutUint64(val, name(k))
				if k.run&valueChunkRunBit != 0 {
					c.putValue(k, val, 0)
				} else {
					c.put(k, bytes.Clone(val))
				}
			}
		})
	}

	// Drop, divide anew and read the stats beside them.
	wg.Go(func() {
		for i := range uint64(400) {
			switch i % 4 {
			case 0:
				c.drop(runKey{db: i / 4 % 2, run: i / 8 % 8})
			case 1:
				c.dropDB(i / 4 % 2)
			case 2:
				c.dropValueChunksFrom(i/4%2, 4)
			case 3:
				c.setBudget([]int64{1 << 20, 16 << 20, 64 << 20, 512 << 20}[i/4%4])
			}
			if st := c.stats(); st.Bytes < 0 || st.Entries < 0 {
				t.Errorf("negative holdings: %+v", st)
			}
		}
	})
	wg.Wait()

	// Check the reads and the state left behind.
	if wrong.Load() != 0 || hits.Load() == 0 {
		t.Fatalf("%d of %d reads returned another key's bytes", wrong.Load(), hits.Load())
	}
	checkShards(t, c)
}

// TestBlockCacheShardedHitRate replays one skewed trace broken up by scans
// against a whole and a divided cache of the same budget and checks that the
// division costs at most two points of hit rate.
func TestBlockCacheShardedHitRate(t *testing.T) {
	// Replay 400000 lookups over 65536 blocks through a cache of 8192.
	rate := func(shards int) float64 {
		// Look up skewed keys, with every fourth lookup part of a scan.
		c := newBlockCacheShards(8<<20, shards)
		r := rand.New(rand.NewPCG(7, 7))
		z := rand.NewZipf(r, 1.1, 8, 65535)
		block := make([]byte, 1<<10)
		scan := uint64(0)
		for i := range 400000 {
			k := cacheKey{run: 1, off: z.Uint64() * 16 << 10}
			if i%4 == 0 {
				k = cacheKey{run: 2, off: scan * 16 << 10}
				scan++
			}
			if c.lookup(k, false) == nil {
				c.put(k, block)
			}
		}

		// Return the share of lookups the cache answered.
		checkShards(t, c)
		st := c.stats()
		return float64(st.DataHits) / float64(st.DataHits+st.DataMisses)
	}

	// Compare the two.
	whole, divided := rate(1), rate(evictShards)
	t.Logf("hit rate: whole %.4f, 32 shards %.4f", whole, divided)
	if divided < whole-0.02 {
		t.Fatalf("32 shards hit %.4f, one shard %.4f", divided, whole)
	}
}

// BenchmarkBlockCacheMiss inserts distinct blocks and values from parallel
// goroutines into a full cache, so each insert evicts, with one eviction shard
// and with 32. Run it with -cpu to see the lock's cost.
func BenchmarkBlockCacheMiss(b *testing.B) {
	const budget = 256 << 20
	for _, bc := range []struct {
		name string
		size int
		put  func(c *blockCache, k cacheKey, data []byte)
	}{
		{"block16K", 16 << 10, func(c *blockCache, k cacheKey, data []byte) { c.put(k, data) }},
		{"value16K", 16 << 10, func(c *blockCache, k cacheKey, data []byte) {
			k.run |= valueChunkRunBit
			c.putValue(k, data, 0)
		}},
	} {
		for _, shards := range []int{1, evictShards} {
			b.Run(fmt.Sprintf("%s/shards=%d", bc.name, shards), func(b *testing.B) {
				// Fill the cache, sharing one buffer among the entries.
				c := newBlockCacheShards(budget, shards)
				data := make([]byte, bc.size)
				var next atomic.Uint64
				for range 2 * budget / bc.size {
					bc.put(c, cacheKey{run: 1, off: next.Add(1) << 14}, data)
				}

				// Insert distinct keys from every goroutine.
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					run := next.Add(1) + 1
					for off := uint64(0); pb.Next(); off += 16 << 10 {
						bc.put(c, cacheKey{run: run, off: off}, data)
					}
				})
			})
		}
	}
}
