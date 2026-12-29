package packcopy

import (
	"context"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

const (
	// defaultSourceCacheBytes bounds the in-memory block LRU held by a
	// SourceStore so hot upper tree pages never repeat disk or remote reads.
	defaultSourceCacheBytes = 128 << 20
	// maxSourceCacheEntryBytes skips huge leaf blocks from the in-memory LRU
	// so they do not evict thousands of hot tree pages.
	maxSourceCacheEntryBytes = 256 << 10
)

// errSourceStoreWrite rejects a write to a SourceStore.
var errSourceStoreWrite = errors.New("source store is read-only")

// memBlockCache is a bounded in-memory LRU of verified StoredBlocks.
type memBlockCache struct {
	// limit bounds the cached payload bytes.
	limit int
	// mtx guards entries, head, tail, and held.
	mtx sync.Mutex
	// entries maps block ref identity to its intrusive LRU node.
	entries map[block.RefKey]*memBlockEntry
	// head is the most-recently used entry and tail is the oldest.
	head, tail *memBlockEntry
	// held is the total payload bytes currently cached.
	held int
}

// memBlockEntry is one intrusive LRU node in memBlockCache.
type memBlockEntry struct {
	// key is the block ref identity.
	key block.RefKey
	// stored is the verified block.
	stored *block.StoredBlock
	// prev and next link the entry from most- to least-recently used.
	prev, next *memBlockEntry
}

// newMemBlockCache builds an empty LRU bounded to limit bytes.
func newMemBlockCache(limit int) *memBlockCache {
	return &memBlockCache{
		limit:   limit,
		entries: make(map[block.RefKey]*memBlockEntry),
	}
}

// get returns the cached block for key, moving it to the front.
func (c *memBlockCache) get(key block.RefKey) (*block.StoredBlock, bool) {
	// Skip disabled caches.
	if c == nil || c.limit <= 0 {
		return nil, false
	}

	// Promote a matching entry to the front of the LRU list.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	e := c.entries[key]
	if e == nil {
		return nil, false
	}
	c.moveToFront(e)
	return e.stored, true
}

// put caches stored under key when it fits within maxSourceCacheEntryBytes.
func (c *memBlockCache) put(key block.RefKey, stored *block.StoredBlock) {
	// Skip disabled caches and oversized leaf blocks.
	if c == nil || c.limit <= 0 || stored == nil || len(stored.Data) > maxSourceCacheEntryBytes {
		return
	}

	// Touch existing entries without re-allocating.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if e := c.entries[key]; e != nil {
		c.moveToFront(e)
		return
	}

	// Evict oldest entries until the new block fits within limit, then insert.
	size := len(stored.Data)
	for c.held+size > c.limit && c.tail != nil {
		old := c.tail
		c.remove(old)
		delete(c.entries, old.key)
		c.held -= len(old.stored.Data)
	}
	e := &memBlockEntry{key: key, stored: stored}
	c.pushFront(e)
	c.entries[key] = e
	c.held += size
}

// pushFront inserts e as the most-recently used entry. Caller holds c.mtx.
func (c *memBlockCache) pushFront(e *memBlockEntry) {
	e.prev, e.next = nil, c.head
	if c.head != nil {
		c.head.prev = e
	} else {
		c.tail = e
	}
	c.head = e
}

// remove unlinks e from the intrusive LRU list. Caller holds c.mtx.
func (c *memBlockCache) remove(e *memBlockEntry) {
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
func (c *memBlockCache) moveToFront(e *memBlockEntry) {
	if c.head == e {
		return
	}
	c.remove(e)
	c.pushFront(e)
}

// SourceStore reads blocks from sources in order, for code that reads a
// graph through a block store, such as a World snapshot. It caches hot blocks
// in memory, cascades batch reads through BatchSources so remote pack stores
// merge nearby extents into single range GETs, and propagates fatal budget or
// SlowDown errors. Writes and the store's other operations are refused.
type SourceStore struct {
	block.StoreOps
	// sources serve the blocks, tried in order.
	sources []Source
	// cache holds hot verified blocks in memory.
	cache *memBlockCache
}

// NewSourceStore returns a read-only store over sources with an in-memory block
// LRU and cascading batch reads.
func NewSourceStore(sources []Source) *SourceStore {
	return &SourceStore{
		sources: sources,
		cache:   newMemBlockCache(defaultSourceCacheBytes),
	}
}

// GetHashType returns the default hash type.
func (s *SourceStore) GetHashType() hash.HashType { return 0 }

// GetSupportedFeatures reports no native features.
func (s *SourceStore) GetSupportedFeatures() block.StoreFeature {
	return block.StoreFeature_STORE_FEATURE_UNKNOWN
}

// BeginReadOperation returns the store itself.
func (s *SourceStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// GetStoredBlock returns the block from the in-memory cache or the first source
// that holds it with bytes matching ref. Fatal budget, SlowDown and context
// cancellation errors stop immediately instead of falling through.
func (s *SourceStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Serve hot blocks directly from memory.
	key := ref.Key()
	if cached, ok := s.cache.get(key); ok {
		return cached, nil
	}

	// Cascade through sources in order, stopping on fatal errors.
	for _, src := range s.sources {
		stored, err := src.GetStoredBlock(ctx, ref)
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if isBudgetOrSlowDown(err) {
			return nil, err
		}
		if err != nil || stored == nil {
			continue
		}

		// Verify returned bytes before caching and returning.
		if ref.VerifyData(stored.Data, false) == nil {
			s.cache.put(key, stored)
			return stored, nil
		}
	}
	return nil, nil
}

// GetStoredBlockBatch deduplicates refs, serves in-memory hits first, and
// cascades unresolved refs through each source in order using BatchSource
// when supported so remote pack stores merge extents into range GETs.
func (s *SourceStore) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	// Skip work for an empty batch.
	if len(refs) == 0 {
		return nil
	}

	// Deduplicate refs and serve in-memory hits immediately.
	results := make([]*block.StoredBlock, len(refs))
	uniqueKeys := make([]block.RefKey, 0, len(refs))
	uniqueRefs := make([]*block.BlockRef, 0, len(refs))
	uniqueSlots := make([][]int, 0, len(refs))
	keyToUnique := make(map[block.RefKey]int, len(refs))
	for i, ref := range refs {
		if ref.GetEmpty() {
			continue
		}
		key := ref.Key()
		if cached, ok := s.cache.get(key); ok {
			results[i] = cached
			continue
		}
		if u, ok := keyToUnique[key]; ok {
			uniqueSlots[u] = append(uniqueSlots[u], i)
			continue
		}
		u := len(uniqueRefs)
		keyToUnique[key] = u
		uniqueKeys = append(uniqueKeys, key)
		uniqueRefs = append(uniqueRefs, ref)
		uniqueSlots = append(uniqueSlots, []int{i})
	}

	// Cascade remaining unique refs through each source in priority order.
	pending := make([]int, len(uniqueRefs))
	for i := range pending {
		pending[i] = i
	}
	for _, src := range s.sources {
		if len(pending) == 0 {
			break
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := s.fillBatchFromSource(ctx, src, uniqueRefs, uniqueKeys, uniqueSlots, &pending, results); err != nil {
			return err
		}
	}

	// Deliver every caller index in order.
	for i := range refs {
		if err := fn(i, results[i], nil); err != nil {
			return err
		}
	}
	return nil
}

// fillBatchFromSource resolves pending unique refs from one source, removing
// verified hits from pending and stopping immediately on fatal errors.
func (s *SourceStore) fillBatchFromSource(
	ctx context.Context,
	src Source,
	uniqueRefs []*block.BlockRef,
	uniqueKeys []block.RefKey,
	uniqueSlots [][]int,
	pending *[]int,
	results []*block.StoredBlock,
) error {
	// Build the sub-slice of refs still unresolved.
	cur := *pending
	subRefs := make([]*block.BlockRef, len(cur))
	for j, u := range cur {
		subRefs[j] = uniqueRefs[u]
	}

	// Read from the source as one batch when supported, else one by one.
	resolved := make([]bool, len(cur))
	handleOne := func(j int, stored *block.StoredBlock, err error) error {
		// Propagate fatal cancellation, budget and SlowDown errors immediately.
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if isBudgetOrSlowDown(err) {
			return err
		}
		if err != nil || stored == nil {
			return nil
		}

		// Verify returned bytes before caching and filling every duplicate slot.
		u := cur[j]
		if uniqueRefs[u].VerifyData(stored.Data, false) != nil {
			return nil
		}
		resolved[j] = true
		s.cache.put(uniqueKeys[u], stored)
		for _, slot := range uniqueSlots[u] {
			results[slot] = stored
		}
		return nil
	}
	if batcher, ok := src.(BatchSource); ok {
		var cbMtx sync.Mutex
		err := batcher.GetStoredBlockBatch(ctx, subRefs, func(j int, stored *block.StoredBlock, err error) error {
			cbMtx.Lock()
			defer cbMtx.Unlock()
			return handleOne(j, stored, err)
		})
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if isBudgetOrSlowDown(err) {
				return err
			}
		}
	} else {
		for j, ref := range subRefs {
			stored, err := src.GetStoredBlock(ctx, ref)
			if herr := handleOne(j, stored, err); herr != nil {
				return herr
			}
		}
	}

	// Compact pending to only the refs still missing after this source.
	next := cur[:0]
	for j, u := range cur {
		if !resolved[j] {
			next = append(next, u)
		}
	}
	*pending = next
	return nil
}

// GetBlock returns the block's bytes.
func (s *SourceStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	stored, err := s.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil {
		return nil, false, err
	}
	return stored.Data, true, nil
}

// GetBlockExists reports whether a source holds the block.
func (s *SourceStore) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	_, found, err := s.GetBlock(ctx, ref)
	return found, err
}

// GetBlockExistsBatch reports whether a source holds each block using one
// batched read.
func (s *SourceStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	out := make([]bool, len(refs))
	err := s.GetStoredBlockBatch(ctx, refs, func(i int, stored *block.StoredBlock, err error) error {
		if err != nil {
			return err
		}
		out[i] = stored != nil
		return nil
	})
	return out, err
}

// PutBlock refuses the write.
func (s *SourceStore) PutBlock(context.Context, []byte, *block.PutOpts) (*block.BlockRef, bool, error) {
	return nil, false, errSourceStoreWrite
}

// PutBlockBatch refuses the write.
func (s *SourceStore) PutBlockBatch(context.Context, []*block.PutBatchEntry) ([]bool, error) {
	return nil, errSourceStoreWrite
}

// RmBlock refuses the write.
func (s *SourceStore) RmBlock(context.Context, *block.BlockRef) error {
	return errSourceStoreWrite
}

// _ checks SourceStore implements StoredBlockBatcher.
var _ block.StoredBlockBatcher = (*SourceStore)(nil)
