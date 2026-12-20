package s4db

import "sync"

// defaultBackgroundSnapshotCacheBytes is the default byte budget for the
// verified immutable block cache shared by background workers within one
// pinned snapshot.
const defaultBackgroundSnapshotCacheBytes = 4 << 20

// bgGhostMax bounds the number of missed block keys remembered per snapshot
// for second-touch admission, preventing one-shot scattered reads from
// allocating cache buffers that are never reused.
const bgGhostMax = 2048

// bgBlockKey identifies one verified immutable run data block within a pinned
// snapshot: the handle, the immutable run ID, and the full checked extent.
type bgBlockKey struct {
	// db numbers the DB handle.
	db uint64
	// run is the immutable run ID.
	run uint64
	// at is the full checked extent (offset, size, and checksum).
	at ref
}

// bgCacheEntry holds one verified immutable block, its second-chance bit, and
// its reference count (+1 while resident in entries, +1 per active worker).
// Its backing slice is recycled only once refs drops to zero after eviction.
type bgCacheEntry struct {
	// key identifies the block in entries.
	key bgBlockKey
	// data holds the verified bytes; immutable while refs > 0 and never aliases sc.block.
	data []byte
	// refs counts cache residency plus active worker pins, guarded by bgBlockCache.mtx.
	refs int32
	// hit records a read since the last eviction pass for second-chance retention.
	hit bool
}

// bgBlockCache is a bounded cache of verified immutable run data blocks shared
// by background readers within a single pinned snapshot. It uses second-touch
// ghost admission so one-shot scattered reads reuse writable sc.block without
// allocating heap buffers, recycles evicted zero-ref buffers within budget to
// eliminate allocator and GC churn under pressure, bypasses oversized blocks
// above budget/4, and must be cleared before the owning snapshot is released.
type bgBlockCache struct {
	// budget is the hard byte limit for resident plus free recycled buffers.
	budget int64
	// mtx guards all mutable fields below.
	mtx sync.Mutex
	// entries maps cached block keys to their entries.
	entries map[bgBlockKey]*bgCacheEntry
	// order holds entries in eviction order for second-chance FIFO replacement.
	order ringQueue[*bgCacheEntry]
	// bytes is the total capacity charged to resident entries.
	bytes int64
	// free holds evicted zero-ref backing buffers available for reuse.
	free [][]byte
	// freeBytes is the total capacity charged to buffers in free.
	freeBytes int64
	// firstKey holds the first missed key so single-miss transactions allocate no map.
	firstKey bgBlockKey
	// hasFirst reports that firstKey is populated.
	hasFirst bool
	// ghost remembers recently missed keys so only repeated blocks allocate
	// cache buffers.
	ghost map[bgBlockKey]struct{}
	// ghostOrder evicts the oldest ghost keys once ghost exceeds bgGhostMax.
	ghostOrder ringQueue[bgBlockKey]
	// released prevents any read, insert, or recycle once the owning snapshot releases.
	released bool
}

// newBGBlockCache constructs a snapshot-scoped background block cache bounded
// by budget bytes, or nil when budget is non-positive.
func newBGBlockCache(budget int64) *bgBlockCache {
	if budget <= 0 {
		return nil
	}
	return &bgBlockCache{budget: budget}
}

// admits reports whether a block of size n fits within the single-block bypass
// cap (budget/4) and positive size bounds.
func (c *bgBlockCache) admits(n int64) bool {
	return c != nil && n > 0 && n <= c.budget/4
}

// lookupOrNote returns a pinned entry for k on a hit (caller must release it
// via releaseEntry). On a miss, it reports admit=true with an optional
// recycled buffer buf only when k fits within budget/4 and was already missed
// earlier in this snapshot, so one-shot scattered reads keep reusing sc.block.
func (c *bgBlockCache) lookupOrNote(k bgBlockKey, n int64) (entry *bgCacheEntry, buf []byte, admit bool) {
	// Return early when disabled.
	if c == nil {
		return nil, nil, false
	}

	// Serve a pinned cache hit or count a miss before checking the ghost filter.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.released {
		return nil, nil, false
	}
	if c.entries != nil {
		if e := c.entries[k]; e != nil {
			e.hit = true
			e.refs++
			bgReadCounters.bgCacheHits.Add(1)
			return e, nil, false
		}
	}
	bgReadCounters.bgCacheMisses.Add(1)
	if n <= 0 || n > c.budget/4 {
		return nil, nil, false
	}

	// Avoid map allocation on single-miss transactions via the inline firstKey slot.
	if !c.hasFirst {
		c.firstKey = k
		c.hasFirst = true
		return nil, nil, false
	}
	if c.ghost == nil {
		if k == c.firstKey {
			return nil, c.takeBufLocked(int(n)), true
		}
		c.ghost = make(map[bgBlockKey]struct{}, 64)
		c.rememberGhostLocked(c.firstKey)
		c.rememberGhostLocked(k)
		return nil, nil, false
	}
	if _, seen := c.ghost[k]; seen {
		delete(c.ghost, k)
		return nil, c.takeBufLocked(int(n)), true
	}
	c.rememberGhostLocked(k)
	return nil, nil, false
}

// rememberGhostLocked adds k to the bounded ghost set while c.mtx is held.
func (c *bgBlockCache) rememberGhostLocked(k bgBlockKey) {
	if _, ok := c.ghost[k]; ok {
		return
	}
	c.ghost[k] = struct{}{}
	c.ghostOrder.push(k)
	for c.ghostOrder.len() > bgGhostMax {
		delete(c.ghost, c.ghostOrder.pop())
	}
}

// takeBufLocked returns an unreferenced backing slice suitable for n bytes
// from free or by evicting a resident victim if budget is full, or nil to let
// readChecked allocate a fresh slice. The caller must hold c.mtx.
func (c *bgBlockCache) takeBufLocked(n int) []byte {
	// Reuse a compatible buffer from the free list first.
	maxCap := n + n/2
	if maxCap < 32<<10 {
		maxCap = 32 << 10
	}
	for i := len(c.free) - 1; i >= 0; i-- {
		b := c.free[i]
		if cap(b) >= n && cap(b) <= maxCap {
			c.free[i] = c.free[len(c.free)-1]
			c.free[len(c.free)-1] = nil
			c.free = c.free[:len(c.free)-1]
			c.freeBytes -= int64(cap(b))
			return b[:0]
		}
	}

	// When the cache is already near budget, evict now so an unreferenced
	// victim's buffer can be reused directly without heap allocation.
	if c.bytes+c.freeBytes+int64(n) > c.budget {
		c.evictLocked(int64(n))
		for i := len(c.free) - 1; i >= 0; i-- {
			b := c.free[i]
			if cap(b) >= n && cap(b) <= maxCap {
				c.free[i] = c.free[len(c.free)-1]
				c.free[len(c.free)-1] = nil
				c.free = c.free[:len(c.free)-1]
				c.freeBytes -= int64(cap(b))
				return b[:0]
			}
		}
	}

	// Allocate a 2-KiB-bucketed buffer (capped at budget/4) so variable-sized
	// ~16 KiB run blocks recycle cleanly without sacrificing cache capacity.
	bucket := (n + (2<<10 - 1)) &^ (2<<10 - 1)
	if int64(bucket) > c.budget/4 {
		bucket = n
	}
	return make([]byte, 0, bucket)
}

// evictLocked drops entries with second-chance FIFO until at least need bytes
// of headroom exist within c.budget. The caller must hold c.mtx.
func (c *bgBlockCache) evictLocked(need int64) {
	// Trim surplus free buffers first if free list alone pushes over budget.
	for c.bytes+c.freeBytes+need > c.budget && len(c.free) > 0 {
		last := c.free[len(c.free)-1]
		c.free[len(c.free)-1] = nil
		c.free = c.free[:len(c.free)-1]
		c.freeBytes -= int64(cap(last))
	}

	// Evict resident entries until c.bytes + need fits within c.budget.
	for c.bytes+need > c.budget && c.order.len() != 0 {
		old := c.order.pop()
		if old.hit {
			old.hit = false
			c.order.push(old)
			continue
		}
		delete(c.entries, old.key)
		c.bytes -= int64(cap(old.data))
		bgReadCounters.bgCacheEvictions.Add(1)
		old.refs--
		if old.refs == 0 {
			c.recycleBufLocked(old.data)
		}
	}
}

// recycleBufLocked saves b in c.free if the cache is live and within budget.
// The caller must hold c.mtx.
func (c *bgBlockCache) recycleBufLocked(b []byte) {
	n := int64(cap(b))
	if c.released || n == 0 || n > c.budget/4 || c.bytes+c.freeBytes+n > c.budget {
		return
	}
	c.free = append(c.free, b[:0])
	c.freeBytes += n
}

// recycleBuf returns an unused buffer after a failed readChecked call.
func (c *bgBlockCache) recycleBuf(b []byte) {
	if c == nil || cap(b) == 0 {
		return
	}
	c.mtx.Lock()
	c.recycleBufLocked(b)
	c.mtx.Unlock()
}

// putPinned inserts verified immutable bytes for k and returns the entry
// pinned for the caller (refs incremented by 1), or nil if not cached. When a
// racing worker already inserted k, its existing entry is returned pinned and
// data is recycled.
func (c *bgBlockCache) putPinned(k bgBlockKey, data []byte) *bgCacheEntry {
	// Skip disabled, oversized, or empty blocks before taking the lock.
	n := int64(cap(data))
	if !c.admits(int64(len(data))) || n > c.budget/4 {
		return nil
	}

	// Insert under the lock if the snapshot is still live.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.released {
		return nil
	}
	if c.entries == nil {
		c.entries = make(map[bgBlockKey]*bgCacheEntry)
	}
	if existing := c.entries[k]; existing != nil {
		existing.hit = true
		existing.refs++
		c.recycleBufLocked(data)
		return existing
	}

	// Evict until the new buffer fits strictly within budget.
	c.evictLocked(n)
	if c.bytes+n > c.budget {
		return nil
	}

	// Record the new entry with refs=2 (+1 cache, +1 caller pin).
	e := &bgCacheEntry{key: k, data: data, refs: 2}
	c.entries[k] = e
	c.order.push(e)
	c.bytes += n
	bgReadCounters.bgCacheAdmits.Add(1)
	return e
}

// releaseEntry drops one worker pin on e, recycling its backing buffer if it
// was already evicted and no other worker holds it.
func (c *bgBlockCache) releaseEntry(e *bgCacheEntry) {
	// Skip nil caches or entries, then drop the worker pin under c.mtx.
	if c == nil || e == nil {
		return
	}
	c.mtx.Lock()
	e.refs--
	if e.refs == 0 {
		c.recycleBufLocked(e.data)
	}
	c.mtx.Unlock()
}

// clear drops every cached block, recycled buffer, and ghost key and marks the
// cache released so no bytes survive past snapshot release.
func (c *bgBlockCache) clear() {
	// Return early when disabled and acquire c.mtx to release all cached state.
	if c == nil {
		return
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()

	// Drop resident entries and recycled buffers so no block bytes outlive the pin.
	for _, e := range c.entries {
		e.refs--
	}
	clear(c.entries)
	c.entries = nil
	c.order = ringQueue[*bgCacheEntry]{}
	clear(c.free)
	c.free = nil
	c.freeBytes = 0

	// Clear the ghost admission filter and mark the cache permanently released.
	clear(c.ghost)
	c.ghost = nil
	c.ghostOrder = ringQueue[bgBlockKey]{}
	c.firstKey = bgBlockKey{}
	c.hasFirst = false
	c.bytes = 0
	c.released = true
}
