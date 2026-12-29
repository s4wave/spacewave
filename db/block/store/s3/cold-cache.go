//go:build !tinygo

package block_store_s3

import "sync"

// coldCache bounds retained values by byte or key cost, evicting the oldest
// access first. Its lock guards only in-memory list and map changes.
type coldCache[K comparable, V any] struct {
	// mtx guards all mutable cache state.
	mtx sync.Mutex
	// entries locates an item in the intrusive LRU ordering.
	entries map[K]*coldCacheEntry[K, V]
	// head is the most recently used entry and tail is the oldest.
	head, tail *coldCacheEntry[K, V]
	// used is the total resident charge.
	used int
	// limit is the immutable maximum charge.
	limit int
}

// coldCacheEntry retains a value, its accounting information, and intrusive
// LRU links.
type coldCacheEntry[K comparable, V any] struct {
	// key identifies the map entry to remove on eviction.
	key K
	// value is the immutable cached entry.
	value V
	// charge is the cost of retaining value.
	charge int
	// prev and next link the entry from most to least recently used.
	prev, next *coldCacheEntry[K, V]
}

// newColdCache creates an empty cache with a positive limit.
func newColdCache[K comparable, V any](limit int) *coldCache[K, V] {
	return &coldCache[K, V]{entries: make(map[K]*coldCacheEntry[K, V]), limit: limit}
}

// get marks a hit used and returns the immutable value, even across eviction.
func (c *coldCache[K, V]) get(key K) (V, bool) {
	return c.lookup(key, true)
}

// peek borrows a value without changing its place in the eviction order.
func (c *coldCache[K, V]) peek(key K) (V, bool) {
	return c.lookup(key, false)
}

// lookup copies an immutable value under the lock. Only its owner may touch it.
func (c *coldCache[K, V]) lookup(key K, touch bool) (V, bool) {
	// A miss does not create state or run an eviction.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	e := c.entries[key]
	if e == nil {
		var zero V
		return zero, false
	}

	// A move borrowing a user tail must not reorder that cache.
	if touch {
		c.moveToFront(e)
	}
	return e.value, true
}

// put caches a value while never exceeding the charge limit. Warm fills only
// use spare capacity. They cannot evict anything a request already read.
func (c *coldCache[K, V]) put(key K, value V, charge int, spareOnly bool) {
	// Existing immutable entries are never installed twice.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.entries[key] != nil || charge > c.limit || spareOnly && charge > c.limit-c.used {
		return
	}

	// Evict from the LRU end until the entire new charge fits.
	for charge > c.limit-c.used && c.tail != nil {
		old := c.tail
		c.remove(old)
		delete(c.entries, old.key)
		c.used -= old.charge
	}
	e := &coldCacheEntry[K, V]{key: key, value: value, charge: charge}
	c.pushFront(e)
	c.entries[key] = e
	c.used += charge
}

// room reports whether the entire charge fits without eviction.
func (c *coldCache[K, V]) room(charge uint64) bool {
	// Installation rechecks after racing foreground loads.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return charge <= uint64(c.limit-c.used) //nolint:gosec // used is at most limit.
}

// pushFront inserts e as the most recently used entry. Caller holds c.mtx.
func (c *coldCache[K, V]) pushFront(e *coldCacheEntry[K, V]) {
	e.prev, e.next = nil, c.head
	if c.head != nil {
		c.head.prev = e
	} else {
		c.tail = e
	}
	c.head = e
}

// remove unlinks e from the intrusive LRU list. Caller holds c.mtx.
func (c *coldCache[K, V]) remove(e *coldCacheEntry[K, V]) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		c.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		c.tail = e.prev
	}
	e.prev, e.next = nil, nil
}

// moveToFront promotes e to the head of the LRU list. Caller holds c.mtx.
func (c *coldCache[K, V]) moveToFront(e *coldCacheEntry[K, V]) {
	if c.head == e {
		return
	}
	c.remove(e)
	c.pushFront(e)
}
