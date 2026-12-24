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
// second-touch admission by all eviction shards together.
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
// excess entries down to the new budget, or every entry when the new budget
// divides the cache into another number of eviction shards. Non-positive budgets
// are ignored.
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
// is always evictShard.mtx before cacheShard.mtx; get takes only RLock.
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

// evictShards is the most eviction shards a cache divides its budget into. Must
// be a power of two.
const evictShards = 32

// minEvictShardBytes is the smallest budget worth an eviction shard of its own.
// A quarter of it holds an external value of maxCachedValueBytes with room for
// a second, so dividing a cache never refuses a block the whole would hold.
// Caches under evictShards times this use fewer shards.
const minEvictShardBytes = 8 << 20

// evictShardCount returns the power of two of eviction shards a cache of budget
// bytes uses.
func evictShardCount(budget int64) int {
	n := evictShards
	for n > 1 && budget/int64(n) < minEvictShardBytes {
		n /= 2
	}
	return n
}

// blockCache holds run blocks, index partitions and filter partitions under
// a byte budget with S3-FIFO replacement: new data blocks enter a small queue
// and move to the main queue only when read again before they leave it, so one
// pass over the file by a merge, the cleaner or an iterator never displaces
// the blocks lookups reuse. Filter and index metadata inserted with putMeta
// enter main with maximum initial hits so data bursts do not evict hot run
// metadata. Evicted small-queue keys are remembered in a ghost set so a block
// read again soon after enters the main queue directly.
//
// Replacement runs in independent shards chosen by key hash, each with its own
// lock, queues, ghost sets and equal part of the budget, so misses of different
// blocks insert and evict in parallel.
type blockCache struct {
	// shards holds the sharded typed reader lookup maps. Together they hold
	// exactly the blocks of the evict shards' items, each updated under the
	// mtx of the evict shard its key belongs to.
	shards [cacheShards]cacheShard
	// evict holds the eviction shards. Those above mask are empty.
	evict [evictShards]evictShard
	// mask is the number of eviction shards in use less one. It changes only
	// with every evict shard locked, so holding any one of them keeps it.
	mask atomic.Uint64
	// budget is the byte limit of the whole cache, changed with mask.
	budget atomic.Int64
}

// evictShard runs S3-FIFO replacement over the keys that hash to it.
type evictShard struct {
	// cache is the cache the shard belongs to, whose reader maps it updates.
	cache *blockCache
	// mtx guards the eviction state below.
	mtx sync.Mutex
	// budget is the shard's part of the byte limit, and bytes the bytes held.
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
	// ghostMax and valueGhostMax are the shard's parts of the cache's ghost
	// set bounds.
	ghostMax, valueGhostMax int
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

// cacheEvents counts what an eviction shard admitted and evicted since the
// cache was made. Every field changes under evictShard.mtx.
type cacheEvents struct {
	// inserts and insertBytes count admitted blocks by class: data, meta.
	inserts, insertBytes [2]uint64
	// duplicates counts inserts of a block already held: concurrent misses
	// of one block, each of which read it.
	duplicates uint64
	// oversize counts blocks refused for exceeding a quarter of the shard's
	// budget, and external values for exceeding the value limit.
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

// ghostMax bounds the ghost sets of all eviction shards together.
const ghostMax = 4096

// newBlockCache returns a cache of budget bytes.
func newBlockCache(budget int64) *blockCache {
	return newBlockCacheShards(budget, evictShardCount(budget))
}

// newBlockCacheShards returns a cache of budget bytes divided into n eviction
// shards, a power of two up to evictShards.
func newBlockCacheShards(budget int64, n int) *blockCache {
	// Make the reader maps and the empty eviction shards.
	c := &blockCache{}
	for i := range c.shards {
		c.shards[i].blocks = make(map[cacheKey]*cacheBlock)
	}
	for i := range c.evict {
		s := &c.evict[i]
		s.cache = c
		s.items = make(map[runKey]map[uint64]*cacheItem)
		s.ghost = make(map[cacheKey]struct{})
		s.valueGhost = make(map[cacheKey]struct{})
	}

	// Divide the budget among the shards in use.
	c.divideLocked(budget, n)
	return c
}

// divideLocked gives the first n eviction shards equal parts of budget and the
// rest none. The caller must hold every evict shard's mtx or own c alone.
func (c *blockCache) divideLocked(budget int64, n int) {
	// Publish the whole budget and the shards in use.
	c.budget.Store(budget)
	c.mask.Store(uint64(n - 1)) // #nosec G115 -- n is between 1 and evictShards.

	// Set each shard's part of the budget and of the ghost bounds.
	for i := range c.evict {
		s := &c.evict[i]
		s.budget, s.ghostMax, s.valueGhostMax = 0, 0, 0
		if i < n {
			s.budget = budget / int64(n)
			s.ghostMax = ghostMax / n
			s.valueGhostMax = valueGhostMax / n
		}
	}
}

// evictHash mixes every bit of k, so blocks at regular offsets of one run
// spread evenly over the eviction shards.
func (k cacheKey) evictHash() uint64 {
	h := (k.db<<40^k.run)*0x9e3779b97f4a7c15 ^ k.off*0xbf58476d1ce4e5b9
	h = (h ^ h>>32) * 0x94d049bb133111eb
	return h >> 32
}

// lockShard locks and returns the eviction shard of k. The caller must unlock
// its mtx.
func (c *blockCache) lockShard(k cacheKey) *evictShard {
	h := k.evictHash()
	for {
		// Try again when setBudget divided the cache anew before the lock.
		mask := c.mask.Load()
		s := &c.evict[h&mask]
		s.mtx.Lock()
		if c.mask.Load() == mask {
			return s
		}
		s.mtx.Unlock()
	}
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

// valueLimits returns the largest external value a cache of budget bytes admits
// on first touch, and the largest it admits on second touch. They follow the
// whole budget, so dividing the cache leaves them alone.
func valueLimits(budget int64) (first, second int64) {
	first = min(smallCachedValueBytes, budget/16)
	return first, max(first, min(maxCachedValueBytes, budget/32))
}

// putValue caches a verified external value under k using a defensive copy so
// caller mutations cannot corrupt cached bytes. The copy is made with no lock
// held. Values enter the bounded values queue, a large one only on its second
// touch, protecting run blocks and metadata from one-shot scans.
func (c *blockCache) putValue(k cacheKey, data []byte, crc uint32) {
	// Refuse a value over the size limit.
	n := int64(len(data))
	if n > maxCachedValueBytes {
		return
	}
	first, second := valueLimits(c.budget.Load())
	if n > second || second <= 0 {
		s := c.lockShard(k)
		s.events.oversize++
		s.mtx.Unlock()
		return
	}

	// Leave a large value out until its second touch, before copying it.
	if n > first {
		s := c.lockShard(k)
		admit := s.admitLargeValueLocked(k)
		s.mtx.Unlock()
		if !admit {
			return
		}
	}
	c.insert(k, bytes.Clone(data), crc, false)
}

// admitLargeValueLocked reports whether the large external value under k was
// touched before and is not yet held, remembering a first touch. The caller
// must hold s.mtx.
func (s *evictShard) admitLargeValueLocked(k cacheKey) bool {
	// Skip a value the cache already holds.
	if _, ok := s.items[k.runKey()][k.off]; ok {
		s.events.duplicates++
		return false
	}

	// Remember a first touch, and take a second out of the ghost set.
	if _, seen := s.valueGhost[k]; !seen {
		s.rememberValueGhost(k)
		return false
	}
	delete(s.valueGhost, k)
	s.events.ghostAdmits++
	return true
}

// insert stores data under k in the values queue (external values), the small
// queue (data blocks) or the main queue (metadata or ghost hits), evicting to
// budget. The cache keeps data, so the caller must not write to it again.
func (c *blockCache) insert(k cacheKey, data []byte, crc uint32, meta bool) {
	// Build the entry before taking the lock.
	blk := &cacheBlock{data: data, crc: crc}
	if meta {
		blk.hits.Store(3)
	}
	it := &cacheItem{key: k, block: blk}
	isVal := k.run&valueChunkRunBit != 0

	// Skip a block the cache already holds.
	s := c.lockShard(k)
	defer s.mtx.Unlock()
	if _, ok := s.items[k.runKey()][k.off]; ok {
		s.events.duplicates++
		return
	}

	// Skip a run block over a quarter of the shard. putValue has checked an
	// external value against its own limit.
	if limit := s.budget / 4; !isVal && (int64(len(data)) > limit || limit <= 0) {
		s.events.oversize++
		return
	}

	// Count the admission.
	cls := classIndex(meta)
	s.events.inserts[cls]++
	s.events.insertBytes[cls] += uint64(len(data))

	// Register the block in items.
	run := s.items[k.runKey()]
	if run == nil {
		run = make(map[uint64]*cacheItem)
		s.items[k.runKey()] = run
	}
	run[k.off] = it

	// Publish the block to its reader shard.
	r := c.shard(k)
	r.mtx.Lock()
	r.blocks[k] = blk
	r.mtx.Unlock()

	// Place external values in their bounded queue, metadata or ghost hits
	// into main, and cold data blocks into small.
	charge := cacheEntryBytes(k, data)
	s.bytes += charge
	if isVal {
		s.values.push(it)
		s.valueBytes += charge
	} else if _, ok := s.ghost[k]; ok || meta {
		if ok && !meta {
			s.events.ghostAdmits++
		}
		delete(s.ghost, k)
		s.main.push(it)
	} else {
		it.small = true
		s.small.push(it)
		s.smallBytes += charge
	}

	// Evict until external values and total cache bytes fit within budget.
	s.evictLocked()
}

// budgetBytes returns the cache's current byte limit.
func (c *blockCache) budgetBytes() int64 {
	return c.budget.Load()
}

// setBudget updates the cache's byte limit and evicts entries above it. A
// budget that calls for another number of eviction shards empties the cache,
// since its keys then belong to other shards.
func (c *blockCache) setBudget(budget int64) {
	// Lock every evict shard, in index order, so none sees half a change.
	for i := range c.evict {
		c.evict[i].mtx.Lock()
		defer c.evict[i].mtx.Unlock()
	}

	// Empty the shards when their number changes.
	n := evictShardCount(budget)
	if uint64(n-1) != c.mask.Load() { // #nosec G115 -- n is between 1 and evictShards.
		for i := range c.evict {
			c.evict[i].resetLocked()
		}
	}

	// Divide the new budget and evict what no longer fits.
	c.divideLocked(budget, n)
	for i := range c.evict {
		c.evict[i].evictLocked()
	}
}

// resetLocked drops every item and ghost key, counting the items as run drops.
// The caller must hold s.mtx.
func (s *evictShard) resetLocked() {
	// Drop the items run by run.
	for rk := range s.items {
		s.dropRunLocked(rk)
	}

	// Forget the emptied queues and the ghost sets.
	s.small, s.main, s.values = ringQueue[*cacheItem]{}, ringQueue[*cacheItem]{}, ringQueue[*cacheItem]{}
	s.ghostOrder, s.valueGhostOrder = ringQueue[cacheKey]{}, ringQueue[cacheKey]{}
	clear(s.ghost)
	clear(s.valueGhost)
}

// evictLocked drops entries until external values stay within a quarter of
// s.budget and total held bytes fit within s.budget. The caller must hold
// s.mtx.
func (s *evictShard) evictLocked() {
	// Keep cached external values bounded to a quarter of the total budget.
	valueLimit := s.budget / 4
	for s.valueBytes > valueLimit && s.values.len() != 0 {
		s.evictValue()
	}

	// Evict across small, main, and values until total bytes fit s.budget.
	for s.bytes > s.budget {
		if s.smallBytes > s.budget/10 && s.small.len() != 0 {
			s.evictSmall()
			continue
		}
		if s.main.len() != 0 {
			s.evictMain()
			continue
		}
		if s.small.len() != 0 {
			s.evictSmall()
			continue
		}
		if s.values.len() != 0 {
			s.evictValue()
			continue
		}
		break
	}
}

// evictValue takes the oldest external value item, giving hit values a second
// chance and dropping cold values immediately.
func (s *evictShard) evictValue() {
	// Skip tombstoned entries dropped with their value chunk.
	it := s.values.pop()
	if it.block == nil {
		return
	}

	// Retain hot values with remaining hits; drop cold values.
	if it.block.hits.Load() > 0 {
		it.block.hits.Add(^uint32(0))
		s.values.push(it)
		s.events.mainKeeps++
		return
	}
	s.valueBytes -= cacheEntryBytes(it.key, it.block.data)
	s.events.smallDrops++
	s.forget(it)
}

// evictSmall takes the oldest small item: promoted to main when it was read,
// else dropped and remembered in the ghost set.
func (s *evictShard) evictSmall() {
	// Take the oldest small item, passing over a dropped run's item.
	it := s.small.pop()
	if it.block == nil {
		return
	}
	s.smallBytes -= cacheEntryBytes(it.key, it.block.data)

	// Promote or drop.
	if it.block.hits.Load() > 0 {
		it.block.hits.Store(0)
		it.small = false
		s.main.push(it)
		s.events.promotions++
		return
	}
	s.events.smallDrops++
	s.forget(it)
	s.remember(it.key)
}

// evictMain takes the oldest main item: reinserted with one fewer hit when
// it was read, else dropped.
func (s *evictShard) evictMain() {
	// Take the oldest main item, passing over a dropped run's item and
	// reinserting one that was read.
	it := s.main.pop()
	switch {
	case it.block == nil:
		return
	case it.block.hits.Load() > 0:
		// Readers only raise the count, so it is still above zero here.
		it.block.hits.Add(^uint32(0))
		s.main.push(it)
		s.events.mainKeeps++
		return
	}
	s.events.mainDrops++
	s.forget(it)
}

// forget removes it from the items, the reader shard and the byte count.
func (s *evictShard) forget(it *cacheItem) {
	// Leave the run's items, and drop a run left empty.
	run := s.items[it.key.runKey()]
	delete(run, it.key.off)
	if len(run) == 0 {
		delete(s.items, it.key.runKey())
	}

	// Leave the reader shard and the count.
	r := s.cache.shard(it.key)
	r.mtx.Lock()
	delete(r.blocks, it.key)
	r.mtx.Unlock()
	s.bytes -= cacheEntryBytes(it.key, it.block.data)
	s.events.evictedBytes += uint64(len(it.block.data))
}

// remember adds k to the ghost set, forgetting the oldest past ghostMax.
func (s *evictShard) remember(k cacheKey) {
	s.ghost[k] = struct{}{}
	s.ghostOrder.push(k)
	for s.ghostOrder.len() > s.ghostMax {
		delete(s.ghost, s.ghostOrder.pop())
	}
}

// rememberValueGhost records a large external value key for second-touch
// admission, forgetting the oldest past valueGhostMax.
func (s *evictShard) rememberValueGhost(k cacheKey) {
	s.valueGhost[k] = struct{}{}
	s.valueGhostOrder.push(k)
	for s.valueGhostOrder.len() > s.valueGhostMax {
		delete(s.valueGhost, s.valueGhostOrder.pop())
	}
}

// drop forgets every block of run in every shard, touching only its items: each
// leaves its queue when eviction reaches it.
func (c *blockCache) drop(run runKey) {
	for i := range c.evict {
		s := &c.evict[i]
		s.mtx.Lock()
		s.dropRunLocked(run)
		s.mtx.Unlock()
	}
}

// dropRunLocked removes the shard's items of run. The caller must hold s.mtx.
func (s *evictShard) dropRunLocked(run runKey) {
	isVal := run.run&valueChunkRunBit != 0
	for _, it := range s.items[run] {
		charge := cacheEntryBytes(it.key, it.block.data)
		s.events.runDrops++
		s.events.evictedBytes += uint64(len(it.block.data))
		s.bytes -= charge
		if isVal {
			s.valueBytes -= charge
		} else if it.small {
			s.smallBytes -= charge
		}
		r := s.cache.shard(it.key)
		r.mtx.Lock()
		delete(r.blocks, it.key)
		r.mtx.Unlock()
		it.block = nil
	}
	delete(s.items, run)
}

// dropRuns forgets every cached run that match selects, one shard at a time.
func (c *blockCache) dropRuns(match func(runKey) bool) {
	for i := range c.evict {
		s := &c.evict[i]
		s.mtx.Lock()
		for rk := range s.items {
			if match(rk) {
				s.dropRunLocked(rk)
			}
		}
		s.mtx.Unlock()
	}
}

// dropDB forgets every run block and cached external value belonging to dbID.
func (c *blockCache) dropDB(dbID uint64) {
	c.dropRuns(func(rk runKey) bool { return rk.db == dbID })
}

// dropValueChunksFrom forgets cached external values in chunks >= minChunk for
// dbID after truncation.
func (c *blockCache) dropValueChunksFrom(dbID, minChunk uint64) {
	c.dropRuns(func(rk runKey) bool {
		return rk.db == dbID && rk.run&valueChunkRunBit != 0 && (rk.run&^valueChunkRunBit) >= minChunk
	})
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
