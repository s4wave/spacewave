package block

import "sync"

// frontCacheBudget bounds the decoded heap one read operation's front cache
// retains, in bytes. Like readMemoBudget, it covers the pages a request's reads
// descend through and stops admitting once full, so an operation that scans a
// large tree keeps only the pages it read first.
const frontCacheBudget = 4 << 20

// decodedBlockFrontCache caches decoded blocks for the front store so
// repeated reads skip decoding. It holds its blocks until the operation ends,
// past their eviction from the shared pool, so it retains at most
// frontCacheBudget bytes and admits only blocks whose heap size it can measure.
// All fields are guarded by mtx.
type decodedBlockFrontCache struct {
	mtx     sync.Mutex
	entries map[decodedBlockCacheKey]Block
	// cost is the decoded heap the entries retain, at most frontCacheBudget.
	cost int
}

// newDecodedBlockFrontCache constructs an empty front cache.
func newDecodedBlockFrontCache() *decodedBlockFrontCache {
	return &decodedBlockFrontCache{
		entries: make(map[decodedBlockCacheKey]Block),
	}
}

// lookup returns the cached block for the key, or nil.
func (c *decodedBlockFrontCache) lookup(key decodedBlockCacheKey) Block {
	if c == nil {
		return nil
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.entries[key]
}

// store caches the block for the key while the budget allows.
func (c *decodedBlockFrontCache) store(key decodedBlockCacheKey, blk Block) {
	// Skip a block without a measurable size.
	if c == nil || blk == nil {
		return
	}
	cost := decodedBlockHeapCost(blk)
	if cost <= 0 {
		return
	}

	// Replace the key's entry, and admit the block while it fits.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.drop(key)
	if c.cost+cost > frontCacheBudget {
		return
	}
	c.entries[key] = blk
	c.cost += cost
}

// drop removes the entry of key, if any. The caller holds mtx.
func (c *decodedBlockFrontCache) drop(key decodedBlockCacheKey) {
	if prev := c.entries[key]; prev != nil {
		c.cost -= decodedBlockHeapCost(prev)
		delete(c.entries, key)
	}
}

// invalidateRef drops every cached entry belonging to the ref.
func (c *decodedBlockFrontCache) invalidateRef(refKey RefKey) {
	if c == nil || refKey == (RefKey{}) {
		return
	}
	c.mtx.Lock()
	for key := range c.entries {
		if key.ref == refKey {
			c.drop(key)
		}
	}
	c.mtx.Unlock()
}

// clear empties the cache.
func (c *decodedBlockFrontCache) clear() {
	if c == nil {
		return
	}
	c.mtx.Lock()
	c.entries, c.cost = make(map[decodedBlockCacheKey]Block), 0
	c.mtx.Unlock()
}
