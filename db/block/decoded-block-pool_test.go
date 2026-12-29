package block

import (
	"math/rand/v2"
	"strconv"
	"sync"
	"testing"
)

// testPoolKey builds a synthetic digest pool key with no removal tracking
// ref for pool-level unit tests.
func testPoolKey(s string) (decodedBlockPoolKey, RefKey) {
	var k decodedBlockPoolKey
	k.scopeID = 1
	k.hasDigest = true
	copy(k.digest[:], s)
	return k, RefKey{}
}

// TestDecodedBlockPoolStoreVisible checks that a store is visible at once and
// that the pool refuses only an entry larger than a shard.
func TestDecodedBlockPoolStoreVisible(t *testing.T) {
	// Store an entry and find it with no wait.
	pool := newDecodedBlockPoolShards(1000)
	ak, ar := testPoolKey("a")
	if !pool.put(ak, ar, decodedBlockCacheEntry{}, 10) {
		t.Fatal("store refused")
	}
	if _, ok := pool.get(ak, ar.extra); !ok {
		t.Fatal("stored entry missing")
	}

	// Refuse an entry over the shard budget and count it.
	bk, br := testPoolKey("big")
	if pool.put(bk, br, decodedBlockCacheEntry{}, 1001) {
		t.Fatal("stored an entry over budget")
	}
	if got := pool.stats().rejections; got != 1 {
		t.Fatalf("rejections = %d, want 1", got)
	}
	checkDecodedBlockPool(t, pool)
}

// TestDecodedBlockPoolBudget checks that stores past the budget evict the
// oldest unread entries and keep the newest.
func TestDecodedBlockPoolBudget(t *testing.T) {
	// Store ten times the budget in entries read once each.
	pool := newDecodedBlockPoolShards(1000)
	for i := range 1000 {
		pk, rk := testPoolKey(strconv.Itoa(i))
		pool.put(pk, rk, decodedBlockCacheEntry{}, 10)
		if _, ok := pool.get(pk, rk.extra); !ok {
			t.Fatalf("entry %d missing after its store", i)
		}
	}

	// The pool holds its budget and the newest entry.
	if got := pool.stats().retained; got > 1000 {
		t.Fatalf("retained %d, budget 1000", got)
	}
	lastKey, lastRef := testPoolKey("999")
	if _, ok := pool.get(lastKey, lastRef.extra); !ok {
		t.Fatal("newest entry evicted")
	}
	firstKey, firstRef := testPoolKey("0")
	if _, ok := pool.get(firstKey, firstRef.extra); ok {
		t.Fatal("oldest entry kept")
	}
	checkDecodedBlockPool(t, pool)
}

// TestDecodedBlockPoolHoldsLargeEntry checks that the shared pool still holds a
// large object body once serve lowers its budget to that of a small host.
func TestDecodedBlockPoolHoldsLargeEntry(t *testing.T) {
	pool := newDecodedBlockPoolShards(DefaultDecodedBlockCacheOptions().MaxCost)
	pool.setMaxCost(60 << 20)
	pk, rk := testPoolKey("body")
	if !pool.put(pk, rk, decodedBlockCacheEntry{}, 3<<20) {
		t.Fatal("refused a 3 MiB entry in a 60 MiB pool")
	}
	if _, ok := pool.get(pk, rk.extra); !ok {
		t.Fatal("a stored entry is missing")
	}
}

// TestDecodedBlockPoolScanResistance checks that a scan of entries read once
// does not evict entries read before it.
func TestDecodedBlockPoolScanResistance(t *testing.T) {
	// Store half the budget in entries that are read.
	pool := newDecodedBlockPoolShards(1000)
	for i := range 50 {
		pk, rk := testPoolKey("hot " + strconv.Itoa(i))
		pool.put(pk, rk, decodedBlockCacheEntry{}, 10)
		pool.get(pk, rk.extra)
	}

	// Scan many times the budget in entries never read.
	for i := range 1000 {
		pk, rk := testPoolKey("scan " + strconv.Itoa(i))
		pool.put(pk, rk, decodedBlockCacheEntry{}, 10)
	}

	// Every read entry survives.
	for i := range 50 {
		pk, rk := testPoolKey("hot " + strconv.Itoa(i))
		if _, ok := pool.get(pk, rk.extra); !ok {
			t.Fatalf("hot entry %d evicted by the scan", i)
		}
	}
	checkDecodedBlockPool(t, pool)
}

// TestDecodedBlockPoolHotEntriesAge checks that entries read often in the past
// leave once reads stop, so they cannot hold the pool against new entries.
func TestDecodedBlockPoolHotEntriesAge(t *testing.T) {
	// Fill the pool with entries read many times.
	pool := newDecodedBlockPoolShards(1000)
	for i := range 100 {
		pk, rk := testPoolKey("old " + strconv.Itoa(i))
		pool.put(pk, rk, decodedBlockCacheEntry{}, 10)
		for range 20 {
			pool.get(pk, rk.extra)
		}
	}

	// Store and read new entries until the old ones are gone.
	for i := range 1000 {
		pk, rk := testPoolKey("new " + strconv.Itoa(i))
		pool.put(pk, rk, decodedBlockCacheEntry{}, 10)
		pool.get(pk, rk.extra)
	}
	for i := range 100 {
		pk, rk := testPoolKey("old " + strconv.Itoa(i))
		if _, ok := pool.get(pk, rk.extra); ok {
			t.Fatalf("old entry %d outlived ten budgets of read entries", i)
		}
	}
	checkDecodedBlockPool(t, pool)
}

// TestDecodedBlockPoolUpdateDeleteClear checks the cost accounting of an
// update in place, a delete and a clear.
func TestDecodedBlockPoolUpdateDeleteClear(t *testing.T) {
	// Replace an entry with a larger one.
	pool := newDecodedBlockPoolShards(1000)
	ak, ar := testPoolKey("a")
	pool.put(ak, ar, decodedBlockCacheEntry{}, 10)
	stale, ok := pool.get(ak, ar.extra)
	if !ok {
		t.Fatal("first entry missing")
	}
	pool.put(ak, ar, decodedBlockCacheEntry{}, 30)
	if got := pool.stats().retained; got != 30 {
		t.Fatalf("retained %d after update, want 30", got)
	}
	checkDecodedBlockPool(t, pool)

	// A delayed deletion of the earlier version must preserve the replacement.
	pool.delIfCurrent(ak, ar.extra, stale.version)
	current, ok := pool.get(ak, ar.extra)
	if !ok || current.version == stale.version {
		t.Fatal("stale deletion removed the replacement")
	}

	// Delete the current version.
	pool.delIfCurrent(ak, ar.extra, current.version)
	if _, ok := pool.get(ak, ar.extra); ok {
		t.Fatal("deleted entry found")
	}
	if got := pool.stats().retained; got != 0 {
		t.Fatalf("retained %d after delete, want 0", got)
	}
	checkDecodedBlockPool(t, pool)

	// Clear a pool of many entries.
	for i := range 50 {
		pk, rk := testPoolKey(strconv.Itoa(i))
		pool.put(pk, rk, decodedBlockCacheEntry{}, 10)
	}
	pool.clear()
	if got := pool.stats().retained; got != 0 {
		t.Fatalf("retained %d after clear, want 0", got)
	}
	checkDecodedBlockPool(t, pool)
}

// TestDecodedBlockPoolRandom runs random operations, from several goroutines
// on a sharded pool, and checks the pool's accounting after each round.
func TestDecodedBlockPoolRandom(t *testing.T) {
	for _, maxCost := range []int64{1000, 64 << 20} {
		pool := newDecodedBlockPoolShards(maxCost)
		budget := pool.shardBudget()
		for round := range 20 {
			// Run each goroutine's operations on keys the others also use.
			var wg sync.WaitGroup
			for g := range 8 {
				wg.Go(func() {
					rng := rand.New(rand.NewPCG(uint64(round), uint64(g)))
					for range 2000 {
						pk, rk := testPoolKey(strconv.Itoa(rng.IntN(300)))
						switch op := rng.IntN(10); {
						case op < 5:
							pool.get(pk, rk.extra)
						case op < 9:
							pool.put(pk, rk, decodedBlockCacheEntry{}, 1+rng.Int64N(budget/8))
						default:
							if value, ok := pool.get(pk, rk.extra); ok {
								pool.delIfCurrent(pk, rk.extra, value.version)
							}
						}
					}
				})
			}
			wg.Wait()
			checkDecodedBlockPool(t, pool)
		}
	}
}

// checkDecodedBlockPool checks that every shard is within its budget, that
// its queues hold exactly its entries with their costs, and that the pool's
// retained cost is their sum.
func checkDecodedBlockPool(t *testing.T, pool *decodedBlockPool) {
	// Check each shard under its lock.
	t.Helper()
	budget := pool.shardBudget()
	var retained int64
	for i := range pool.shards {
		s := &pool.shards[i]
		s.mtx.Lock()
		queued := 0
		for _, q := range []*decodedBlockQueue{&s.probation, &s.main} {
			// Walk the queue forward, checking links, membership and cost.
			var cost int64
			var prev *decodedBlockPoolEntry
			for e := q.head; e != nil; e = e.next {
				if e.prev != prev || e.queue != q || s.entries[e.key] != e {
					t.Fatalf("shard %d: entry %+v is mislinked", i, e.key)
				}
				cost += e.cost
				prev = e
				queued++
			}
			if prev != q.tail || cost != q.cost {
				t.Fatalf("shard %d: queue tail or cost %d, want %d", i, q.cost, cost)
			}
			retained += cost
		}
		if queued != len(s.entries) {
			t.Fatalf("shard %d: %d entries queued, %d mapped", i, queued, len(s.entries))
		}
		if s.extraRefs != nil && len(s.extraRefs.toID) != len(s.extraRefs.byID) {
			t.Fatalf("shard %d: extraRefs toID=%d byID=%d", i, len(s.extraRefs.toID), len(s.extraRefs.byID))
		}
		if total := s.probation.cost + s.main.cost; total > budget {
			t.Fatalf("shard %d: cost %d over budget %d", i, total, budget)
		}
		s.mtx.Unlock()
	}

	// The pool's retained counter matches the queues.
	if got := pool.stats().retained; got != retained {
		t.Fatalf("retained %d, queues hold %d", got, retained)
	}
}
