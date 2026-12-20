package s4db

import (
	"bytes"
	"sync"
	"sync/atomic"
)

// valueChunkRunBit marks cacheKey.run entries belonging to external value
// chunks rather than LSM runs so run IDs and value chunk numbers never collide.
const valueChunkRunBit = uint64(1) << 63

// smallCachedValueBytes is the maximum external value size admitted on first
// touch into blockCache. Larger hot external values up to maxCachedValueBytes
// require a second touch through valueGhost so one-shot large blobs never
// displace smaller hot values.
const smallCachedValueBytes = 64 << 10

// maxCachedValueBytes caps the largest single external value admitted into
// blockCache even on repeated touches (further bounded by budget/32 so small
// device caches <= 2 MiB keep a 64 KiB ceiling).
const maxCachedValueBytes = 1 << 20

// valueGhostMax bounds the number of large external value keys remembered for
// second-touch admission.
const valueGhostMax = 2048

// valueEntryOverhead approximates the per-entry heap overhead (cacheBlock,
// cacheItem, map slots, and queue entry) charged alongside cap(data) for
// external values so small cached values stay within CacheBytes.
const valueEntryOverhead = 256

// cacheEntryBytes returns the byte charge for one cache entry: len(data) for
// run blocks and metadata, and cap(data)+valueEntryOverhead for external
// values so thousands of small values cannot exceed the byte budget.
func cacheEntryBytes(k cacheKey, data []byte) int64 {
	if k.run&valueChunkRunBit != 0 {
		return int64(cap(data)) + valueEntryOverhead
	}
	return int64(len(data))
}

// defaultCacheBytes is the budget of the cache shared by every DB opened
// without its own.
const defaultCacheBytes = 512 << 20

// sharedCache is the block cache of every DB in the process opened without a
// budget of its own, so the process holds defaultCacheBytes of blocks however
// many DBs it opens. It is allocated on first use, and its blocks only as read.
var sharedCache = sync.OnceValue(func() *blockCache {
	return newBlockCache(defaultCacheBytes)
})

// SetSharedCacheBytes sets the byte budget of the process-wide shared block
// cache used by handles opened with a zero CacheBytes option, evicting any
// excess entries down to the new budget. Non-positive budgets are ignored.
func SetSharedCacheBytes(budget int64) {
	if budget <= 0 {
		return
	}
	sharedCache().setBudget(budget)
}

// SharedCacheBytes returns the byte budget of the process-wide shared block
// cache.
func SharedCacheBytes() int64 {
	return sharedCache().budgetBytes()
}

// lastCacheDB numbers the DB handles of the process, so handles sharing a
// cache never share a key.
var lastCacheDB atomic.Uint64

// runKey identifies one run of one DB handle in a cache.
type runKey struct {
	// db numbers the handle, from lastCacheDB.
	db uint64
	// run is the run id.
	run uint64
}

// cacheKey identifies a cached block: the handle, the run and the block's
// offset.
type cacheKey struct {
	// db numbers the handle, from lastCacheDB.
	db uint64
	// run is the run id.
	run uint64
	// off is the block's file offset.
	off uint64
}

// runKey returns the run k belongs to.
func (k cacheKey) runKey() runKey {
	return runKey{db: k.db, run: k.run}
}

// cacheBlock is what a reader sees of a cached block.
type cacheBlock struct {
	// data holds the block's bytes. They never change.
	data []byte
	// hits counts reads since insertion, capped at three. S3-FIFO promotes
	// a small-queue item with any hits and keeps a main-queue item with
	// some. Readers count without the write lock, so it is atomic.
	hits atomic.Uint32
	// crc holds the CRC-32C of data when validated on lookup (external values).
	crc uint32
}

// cacheItem is a cached block's place in the queues.
type cacheItem struct {
	// key identifies the block.
	key cacheKey
	// block holds the bytes and the hit count. A dropped run's item has
	// none, so the bytes are free while the item still waits in its queue.
	block *cacheBlock
	// small reports that the item waits in the small queue.
	small bool
}

// ringQueue is a FIFO queue backed by a circular slice so steady-state
// evictions and reinsertions never shift or reallocate the backing array.
type ringQueue[T any] struct {
	// buf holds queued entries in circular order starting at head.
	buf []T
	// head indexes the oldest entry.
	head int
	// count is the number of live entries.
	count int
}

// len returns the number of entries in the queue.
func (q *ringQueue[T]) len() int {
	return q.count
}

// push appends v to the tail of the queue, doubling capacity only when full.
func (q *ringQueue[T]) push(v T) {
	// Grow the backing slice in circular order only when full.
	if q.count == len(q.buf) {
		n := max(16, 2*len(q.buf))
		next := make([]T, n)
		first := copy(next, q.buf[q.head:])
		copy(next[first:], q.buf[:q.head])
		q.buf, q.head = next, 0
	}
	idx := q.head + q.count
	if idx >= len(q.buf) {
		idx -= len(q.buf)
	}
	q.buf[idx] = v
	q.count++
}

// pop removes and returns the oldest entry, zeroing its slot so evicted items
// do not pin backing memory.
func (q *ringQueue[T]) pop() T {
	// Clear the popped slot and advance head around the ring.
	v := q.buf[q.head]
	var zero T
	q.buf[q.head] = zero
	q.head++
	if q.head == len(q.buf) {
		q.head = 0
	}
	q.count--
	return v
}

// cacheShards partitions the reader lookup map so parallel lookups avoid both
// sync.Map interface boxing and single-lock contention. Must be a power of two.
const cacheShards = 64

// cacheShard guards one stripe of the typed reader lookup map. Lock ordering
// is always blockCache.mtx before cacheShard.mtx; get takes only RLock.
type cacheShard struct {
	// mtx guards blocks.
	mtx sync.RWMutex
	// blocks maps cached keys in this shard to their *cacheBlock.
	blocks map[cacheKey]*cacheBlock
	// reads counts lookups by class (data, meta) and outcome (miss, hit)
	// without the lock. Counting by shard keeps readers of different shards
	// from writing one counter.
	reads [2][2]atomic.Uint64
	// values counts external value lookups by outcome (miss, hit), the same
	// way.
	values [2]atomic.Uint64
}

// blockCache holds run blocks, index partitions and filter partitions under
// a byte budget with S3-FIFO replacement: new data blocks enter a small queue
// and move to the main queue only when read again before they leave it, so one
// pass over the file by a merge, the cleaner or an iterator never displaces
// the blocks lookups reuse. Filter and index metadata inserted with putMeta
// enter main with maximum initial hits so data bursts do not evict hot run
// metadata. Evicted small-queue keys are remembered in a ghost set so a block
// read again soon after enters the main queue directly.
type blockCache struct {
	// shards holds the sharded typed reader lookup maps. Together they hold
	// exactly the blocks of items, updated under mtx.
	shards [cacheShards]cacheShard
	// mtx guards the eviction state below.
	mtx sync.Mutex
	// budget is the byte limit, and bytes the bytes held.
	budget, bytes int64
	// items maps each cached run, then each block offset, to its item, so
	// dropping a run finds its items alone.
	items map[runKey]map[uint64]*cacheItem
	// small and main are the two FIFO queues, oldest first. A dropped run's
	// items stay queued without their block, and eviction passes over them.
	small, main ringQueue[*cacheItem]
	// smallBytes is the bytes in small. It is kept at a tenth of the
	// budget.
	smallBytes int64
	// values holds cached external values in second-chance FIFO order, bounded
	// to a quarter of budget so external values never displace LSM blocks.
	values ringQueue[*cacheItem]
	// valueBytes is the charged bytes held in values.
	valueBytes int64
	// ghost remembers keys evicted from small, bounded to ghostMax.
	ghost map[cacheKey]struct{}
	// ghostOrder holds ghost keys oldest first.
	ghostOrder ringQueue[cacheKey]
	// valueGhost remembers large (> smallCachedValueBytes) external value keys
	// seen once so only repeated hot large values enter values.
	valueGhost map[cacheKey]struct{}
	// valueGhostOrder holds valueGhost keys oldest first.
	valueGhostOrder ringQueue[cacheKey]
	// events counts admissions and evictions, under mtx.
	events cacheEvents
}

// cacheEvents counts what the cache admitted and evicted since it was made.
// Every field changes under blockCache.mtx.
type cacheEvents struct {
	// inserts and insertBytes count admitted blocks by class: data, meta.
	inserts, insertBytes [2]uint64
	// duplicates counts inserts of a block already held: concurrent misses
	// of one block, each of which read it.
	duplicates uint64
	// oversize counts blocks refused for exceeding a quarter of the budget.
	oversize uint64
	// ghostAdmits counts data blocks admitted to main from the ghost set.
	ghostAdmits uint64
	// promotions counts small items moved to main for being read.
	promotions uint64
	// smallDrops counts small items evicted unread, to the ghost set.
	smallDrops uint64
	// mainKeeps counts main items reinserted for being read.
	mainKeeps uint64
	// mainDrops counts main items evicted.
	mainDrops uint64
	// runDrops counts items dropped with their run by a merge or close.
	runDrops uint64
	// evictedBytes counts the bytes of smallDrops, mainDrops and runDrops.
	evictedBytes uint64
}

// classIndex returns the counter index of a block class.
func classIndex(meta bool) int {
	if meta {
		return 1
	}
	return 0
}

// lookup returns the cached block, or nil, counting the outcome under the
// block's class.
func (c *blockCache) lookup(k cacheKey, meta bool) []byte {
	// Read the block, then count the outcome in the key's shard.
	b := c.get(k)
	hit := 0
	if b != nil {
		hit = 1
	}
	c.shard(k).reads[classIndex(meta)][hit].Add(1)
	return b
}

// ghostMax bounds the ghost set.
const ghostMax = 4096

// newBlockCache returns a cache of budget bytes.
func newBlockCache(budget int64) *blockCache {
	c := &blockCache{
		budget:     budget,
		items:      make(map[runKey]map[uint64]*cacheItem),
		ghost:      make(map[cacheKey]struct{}),
		valueGhost: make(map[cacheKey]struct{}),
	}
	for i := range c.shards {
		c.shards[i].blocks = make(map[cacheKey]*cacheBlock)
	}
	return c
}

// shard returns the reader shard for k.
func (c *blockCache) shard(k cacheKey) *cacheShard {
	h := (k.db<<40^k.run)*0x9e3779b97f4a7c15 ^ (k.off >> 12)
	return &c.shards[h&(cacheShards-1)]
}

// get returns the cached block, or nil.
func (c *blockCache) get(k cacheKey) []byte {
	// Find the block in its typed shard without interface boxing.
	s := c.shard(k)
	s.mtx.RLock()
	b := s.blocks[k]
	s.mtx.RUnlock()
	if b == nil {
		return nil
	}

	// Count the read up to the cap. A reader that loses the swap reads the
	// count again, so the cap holds under any number of readers.
	for {
		h := b.hits.Load()
		if h >= 3 || b.hits.CompareAndSwap(h, h+1) {
			break
		}
	}
	return b.data
}

// getChecked returns a cached external value only when its length and CRC-32C
// match the requested reference, or nil on a miss or mismatch.
func (c *blockCache) getChecked(k cacheKey, n, crc uint32) []byte {
	// Find the entry and verify length and CRC before counting the hit.
	s := c.shard(k)
	s.mtx.RLock()
	b := s.blocks[k]
	s.mtx.RUnlock()
	if b == nil || len(b.data) != int(n) || b.crc != crc {
		s.values[0].Add(1)
		return nil
	}
	s.values[1].Add(1)

	// Count the read up to the S3-FIFO cap.
	for {
		h := b.hits.Load()
		if h >= 3 || b.hits.CompareAndSwap(h, h+1) {
			break
		}
	}
	return b.data
}

// put caches a data block under k, evicting as the budget requires.
func (c *blockCache) put(k cacheKey, data []byte) {
	c.insert(k, data, 0, false)
}

// putMeta caches a filter or index partition under k directly in the main
// queue with maximum retention hits so data-block scans do not evict run
// metadata.
func (c *blockCache) putMeta(k cacheKey, data []byte) {
	c.insert(k, data, 0, true)
}

// putValue caches a verified external value under k using a defensive copy so
// caller mutations cannot corrupt cached bytes. Entries enter S3-FIFO's small
// queue unless promoted from the ghost set, protecting hot run blocks and
// metadata from one-shot scans.
func (c *blockCache) putValue(k cacheKey, data []byte, crc uint32) {
	if int64(len(data)) > maxCachedValueBytes {
		return
	}
	c.insert(k, data, crc, false)
}

// insert stores data under k in either the small queue (data blocks and cold
// external values) or the main queue (metadata or ghost hits), evicting to
// budget.
func (c *blockCache) insert(k cacheKey, data []byte, crc uint32, meta bool) {
	// Skip a block the cache already holds.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if _, ok := c.items[k.runKey()][k.off]; ok {
		c.events.duplicates++
		return
	}

	// Skip a block larger than its class may hold. External values up to
	// smallCachedValueBytes (and budget/16) admit on first touch; larger
	// external values up to min(maxCachedValueBytes, budget/32) require a
	// second touch via valueGhost so one-shot large blobs never pollute values.
	limit := c.budget / 4
	isVal := k.run&valueChunkRunBit != 0
	if isVal {
		smallLimit := min(smallCachedValueBytes, c.budget/16)
		largeLimit := min(maxCachedValueBytes, c.budget/32)
		limit = max(smallLimit, largeLimit)
		if int64(len(data)) > limit || limit <= 0 {
			c.events.oversize++
			return
		}
		if int64(len(data)) > smallLimit {
			if _, seen := c.valueGhost[k]; !seen {
				c.rememberValueGhost(k)
				return
			}
			delete(c.valueGhost, k)
			c.events.ghostAdmits++
		}
	} else if int64(len(data)) > limit || limit <= 0 {
		c.events.oversize++
		return
	}

	// Count the admission and clone external value bytes for caller ownership.
	cls := classIndex(meta)
	c.events.inserts[cls]++
	c.events.insertBytes[cls] += uint64(len(data))
	stored := data
	if k.run&valueChunkRunBit != 0 {
		stored = bytes.Clone(data)
	}

	// Register the block in items.
	blk := &cacheBlock{data: stored, crc: crc}
	if meta {
		blk.hits.Store(3)
	}
	it := &cacheItem{key: k, block: blk}
	run := c.items[k.runKey()]
	if run == nil {
		run = make(map[uint64]*cacheItem)
		c.items[k.runKey()] = run
	}
	run[k.off] = it

	// Publish the block to its reader shard.
	s := c.shard(k)
	s.mtx.Lock()
	s.blocks[k] = blk
	s.mtx.Unlock()

	// Place external values in their bounded queue, metadata or ghost hits
	// into main, and cold data blocks into small.
	charge := cacheEntryBytes(k, stored)
	c.bytes += charge
	if k.run&valueChunkRunBit != 0 {
		c.values.push(it)
		c.valueBytes += charge
	} else if _, ok := c.ghost[k]; ok || meta {
		if ok && !meta {
			c.events.ghostAdmits++
		}
		delete(c.ghost, k)
		c.main.push(it)
	} else {
		it.small = true
		c.small.push(it)
		c.smallBytes += charge
	}

	// Evict until external values and total cache bytes fit within budget.
	c.evictLocked()
}

// budgetBytes returns the cache's current byte limit.
func (c *blockCache) budgetBytes() int64 {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.budget
}

// setBudget updates the cache's byte limit and evicts entries above it.
func (c *blockCache) setBudget(budget int64) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.budget = budget
	c.evictLocked()
}

// evictLocked drops entries until external values stay within a quarter of
// c.budget and total held bytes fit within c.budget. The caller must hold
// c.mtx.
func (c *blockCache) evictLocked() {
	// Keep cached external values bounded to a quarter of the total budget.
	valueLimit := c.budget / 4
	for c.valueBytes > valueLimit && c.values.len() != 0 {
		c.evictValue()
	}

	// Evict across small, main, and values until total bytes fit c.budget.
	for c.bytes > c.budget {
		if c.smallBytes > c.budget/10 && c.small.len() != 0 {
			c.evictSmall()
			continue
		}
		if c.main.len() != 0 {
			c.evictMain()
			continue
		}
		if c.small.len() != 0 {
			c.evictSmall()
			continue
		}
		if c.values.len() != 0 {
			c.evictValue()
			continue
		}
		break
	}
}

// evictValue takes the oldest external value item, giving hit values a second
// chance and dropping cold values immediately.
func (c *blockCache) evictValue() {
	// Skip tombstoned entries dropped with their value chunk.
	it := c.values.pop()
	if it.block == nil {
		return
	}

	// Retain hot values with remaining hits; drop cold values.
	if it.block.hits.Load() > 0 {
		it.block.hits.Add(^uint32(0))
		c.values.push(it)
		c.events.mainKeeps++
		return
	}
	c.valueBytes -= cacheEntryBytes(it.key, it.block.data)
	c.events.smallDrops++
	c.forget(it)
}

// evictSmall takes the oldest small item: promoted to main when it was read,
// else dropped and remembered in the ghost set.
func (c *blockCache) evictSmall() {
	// Take the oldest small item, passing over a dropped run's item.
	it := c.small.pop()
	if it.block == nil {
		return
	}
	c.smallBytes -= cacheEntryBytes(it.key, it.block.data)

	// Promote or drop.
	if it.block.hits.Load() > 0 {
		it.block.hits.Store(0)
		it.small = false
		c.main.push(it)
		c.events.promotions++
		return
	}
	c.events.smallDrops++
	c.forget(it)
	c.remember(it.key)
}

// evictMain takes the oldest main item: reinserted with one fewer hit when
// it was read, else dropped.
func (c *blockCache) evictMain() {
	// Take the oldest main item, passing over a dropped run's item and
	// reinserting one that was read.
	it := c.main.pop()
	switch {
	case it.block == nil:
		return
	case it.block.hits.Load() > 0:
		// Readers only raise the count, so it is still above zero here.
		it.block.hits.Add(^uint32(0))
		c.main.push(it)
		c.events.mainKeeps++
		return
	}
	c.events.mainDrops++
	c.forget(it)
}

// forget removes it from the items, the reader shard and the byte count.
func (c *blockCache) forget(it *cacheItem) {
	// Leave the run's items, and drop a run left empty.
	run := c.items[it.key.runKey()]
	delete(run, it.key.off)
	if len(run) == 0 {
		delete(c.items, it.key.runKey())
	}

	// Leave the reader shard and the count.
	s := c.shard(it.key)
	s.mtx.Lock()
	delete(s.blocks, it.key)
	s.mtx.Unlock()
	c.bytes -= cacheEntryBytes(it.key, it.block.data)
	c.events.evictedBytes += uint64(len(it.block.data))
}

// remember adds k to the ghost set, forgetting the oldest past ghostMax.
func (c *blockCache) remember(k cacheKey) {
	c.ghost[k] = struct{}{}
	c.ghostOrder.push(k)
	for c.ghostOrder.len() > ghostMax {
		delete(c.ghost, c.ghostOrder.pop())
	}
}

// rememberValueGhost records a large external value key for second-touch
// admission, forgetting the oldest past valueGhostMax.
func (c *blockCache) rememberValueGhost(k cacheKey) {
	c.valueGhost[k] = struct{}{}
	c.valueGhostOrder.push(k)
	for c.valueGhostOrder.len() > valueGhostMax {
		delete(c.valueGhost, c.valueGhostOrder.pop())
	}
}

// drop forgets every block of run, touching only its items: each leaves its
// queue when eviction reaches it.
func (c *blockCache) drop(run runKey) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.dropRunLocked(run)
}

// dropRunLocked removes every item of run while c.mtx is held.
func (c *blockCache) dropRunLocked(run runKey) {
	isVal := run.run&valueChunkRunBit != 0
	for _, it := range c.items[run] {
		charge := cacheEntryBytes(it.key, it.block.data)
		c.events.runDrops++
		c.events.evictedBytes += uint64(len(it.block.data))
		c.bytes -= charge
		if isVal {
			c.valueBytes -= charge
		} else if it.small {
			c.smallBytes -= charge
		}
		s := c.shard(it.key)
		s.mtx.Lock()
		delete(s.blocks, it.key)
		s.mtx.Unlock()
		it.block = nil
	}
	delete(c.items, run)
}

// dropDB forgets every run block and cached external value belonging to dbID.
func (c *blockCache) dropDB(dbID uint64) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	for rk := range c.items {
		if rk.db == dbID {
			c.dropRunLocked(rk)
		}
	}
}

// dropValueChunksFrom forgets cached external values in chunks >= minChunk for
// dbID after truncation.
func (c *blockCache) dropValueChunksFrom(dbID, minChunk uint64) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	for rk := range c.items {
		if rk.db == dbID && rk.run&valueChunkRunBit != 0 && (rk.run&^valueChunkRunBit) >= minChunk {
			c.dropRunLocked(rk)
		}
	}
}

// rangeBlocks visits every entry held by the reader shards (for tests).
func (c *blockCache) rangeBlocks(fn func(cacheKey, *cacheBlock)) {
	for i := range c.shards {
		s := &c.shards[i]
		s.mtx.RLock()
		for k, b := range s.blocks {
			fn(k, b)
		}
		s.mtx.RUnlock()
	}
}
