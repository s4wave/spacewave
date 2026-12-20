package blob

import (
	"container/list"
	"sync"
)

// chunkPoolKey identifies one decoded chunk belonging to a logical blob owner
// within a ChunkPool.
type chunkPoolKey struct {
	owner uint64
	idx   int
}

// chunkPoolEntry holds one immutable decoded chunk in a ChunkPool's LRU list.
type chunkPoolEntry struct {
	key  chunkPoolKey
	data []byte
}

// ChunkPool is a concurrency-safe bounded LRU cache of immutable decoded blob
// chunks shared across multiple Readers (such as open Git packfile readers in
// one Store). Callers must treat returned slices as read-only.
type ChunkPool struct {
	mtx     sync.Mutex
	limit   int
	size    int
	entries map[chunkPoolKey]*list.Element
	order   *list.List
	closed  bool
}

// NewChunkPool constructs a ChunkPool capped at limit bytes. A non-positive
// limit creates a no-op pool that retains no chunks.
func NewChunkPool(limit int) *ChunkPool {
	return &ChunkPool{
		limit:   limit,
		entries: make(map[chunkPoolKey]*list.Element),
		order:   list.New(),
	}
}

// Get returns the cached chunk for (owner, idx) and promotes it to most
// recently used, or (nil, false) on miss.
func (p *ChunkPool) Get(owner uint64, idx int) ([]byte, bool) {
	// Skip disabled pools before locking.
	if p == nil || p.limit <= 0 {
		return nil, false
	}

	// Look up the entry and promote hits to the front of the LRU list.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if p.closed {
		return nil, false
	}
	elem := p.entries[chunkPoolKey{owner: owner, idx: idx}]
	if elem == nil {
		return nil, false
	}
	p.order.MoveToFront(elem)
	return elem.Value.(*chunkPoolEntry).data, true
}

// Put retains data under (owner, idx), evicting least recently used entries
// across all owners until total retained bytes fit within limit. Chunks larger
// than limit bypass the pool without displacing existing entries.
func (p *ChunkPool) Put(owner uint64, idx int, data []byte) {
	// Skip disabled, empty, or oversized chunks before locking.
	if p == nil || p.limit <= 0 || len(data) == 0 || len(data) > p.limit {
		return
	}

	// Promote an existing entry or evict LRU entries to fit the new chunk.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if p.closed {
		return
	}
	key := chunkPoolKey{owner: owner, idx: idx}
	if elem := p.entries[key]; elem != nil {
		p.order.MoveToFront(elem)
		return
	}
	for p.size+len(data) > p.limit && p.order.Len() > 0 {
		oldest := p.order.Back()
		entry := oldest.Value.(*chunkPoolEntry)
		delete(p.entries, entry.key)
		p.order.Remove(oldest)
		p.size -= len(entry.data)
	}

	// Record the new chunk at the front of the LRU list.
	elem := p.order.PushFront(&chunkPoolEntry{key: key, data: data})
	p.entries[key] = elem
	p.size += len(data)
}

// Forget drops every cached chunk belonging to owner.
func (p *ChunkPool) Forget(owner uint64) {
	// Skip disabled pools before locking.
	if p == nil {
		return
	}

	// Remove all matching entries and reclaim their byte accounting.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	for key, elem := range p.entries {
		if key.owner != owner {
			continue
		}
		entry := elem.Value.(*chunkPoolEntry)
		delete(p.entries, key)
		p.order.Remove(elem)
		p.size -= len(entry.data)
	}
}

// Clear drops all cached chunks and marks the pool closed so no future Put
// retains bytes after its owning scope closes.
func (p *ChunkPool) Clear() {
	// Skip nil pools before locking.
	if p == nil {
		return
	}

	// Release all entries and close the pool.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	clear(p.entries)
	p.order.Init()
	p.size = 0
	p.closed = true
}

// Size returns the total chunk bytes currently retained in the pool.
func (p *ChunkPool) Size() int {
	if p == nil {
		return 0
	}
	p.mtx.Lock()
	defer p.mtx.Unlock()
	return p.size
}
