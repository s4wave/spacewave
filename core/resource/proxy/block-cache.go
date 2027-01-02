//go:build !js

package proxy

import "sync"

// DefaultBlockCacheBytes is the default memory cap (32 MiB) for cached immutable
// plugin asset blocks fetched from a remote daemon.
const DefaultBlockCacheBytes = 32 * 1024 * 1024

// BlockCache is a bounded, concurrency-safe cache of immutable content-addressed
// blocks keyed by digest string.
type BlockCache struct {
	// mtx guards entries, order, and usedBytes.
	mtx sync.RWMutex
	// maxBytes bounds the total cached byte length.
	maxBytes int
	// usedBytes tracks the sum of byte lengths currently stored.
	usedBytes int
	// entries maps block digest keys to immutable payload slices.
	entries map[string][]byte
	// order tracks insertion order for O(1) FIFO eviction starting at head.
	order []string
	head  int
}

// NewBlockCache constructs a BlockCache capped at maxBytes (defaulting to DefaultBlockCacheBytes).
func NewBlockCache(maxBytes int) *BlockCache {
	if maxBytes <= 0 {
		maxBytes = DefaultBlockCacheBytes
	}
	return &BlockCache{
		maxBytes: maxBytes,
		entries:  make(map[string][]byte),
	}
}

// Get returns the cached immutable bytes for digest, if present.
func (c *BlockCache) Get(digest string) ([]byte, bool) {
	c.mtx.RLock()
	defer c.mtx.RUnlock()
	data, ok := c.entries[digest]
	return data, ok
}

// Put stores a copy of an immutable block under digest, evicting oldest entries when over maxBytes.
func (c *BlockCache) Put(digest string, data []byte) {
	// Copy caller-supplied bytes so subsequent caller reuse cannot mutate cached data.
	if digest == "" || len(data) == 0 || len(data) > c.maxBytes {
		return
	}
	cp := append([]byte(nil), data...)
	c.PutOwned(digest, cp)
}

// PutOwned stores a caller-owned immutable slice without copying it.
func (c *BlockCache) PutOwned(digest string, data []byte) {
	// Ignore empty keys or single blocks larger than the entire cache cap.
	if digest == "" || len(data) == 0 || len(data) > c.maxBytes {
		return
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if _, exists := c.entries[digest]; exists {
		return
	}

	// Evict oldest blocks until the new entry fits within maxBytes.
	for c.usedBytes+len(data) > c.maxBytes && c.head < len(c.order) {
		oldest := c.order[c.head]
		c.order[c.head] = ""
		c.head++
		if prev, ok := c.entries[oldest]; ok {
			c.usedBytes -= len(prev)
			delete(c.entries, oldest)
		}
	}
	if c.head == len(c.order) {
		c.order = c.order[:0]
		c.head = 0
	} else if c.head >= 64 && c.head*2 >= len(c.order) {
		remaining := copy(c.order, c.order[c.head:])
		clear(c.order[remaining:])
		c.order = c.order[:remaining]
		c.head = 0
	}
	c.entries[digest] = data
	c.order = append(c.order, digest)
	c.usedBytes += len(data)
}

// Len returns the number of cached blocks.
func (c *BlockCache) Len() int {
	c.mtx.RLock()
	defer c.mtx.RUnlock()
	return len(c.entries)
}
