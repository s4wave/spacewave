package git_block

import (
	"container/list"
	"sync"

	"github.com/go-git/go-git/v6/plumbing/format/idxfile"
	"github.com/s4wave/spacewave/db/block"
)

// packIndexCacheLimit bounds the index bytes sharedPackIndexes retains. An
// object costs about 28 bytes, so the limit holds the indexes of about two
// million objects.
const packIndexCacheLimit = 64 << 20

// packIndexFixedSize is the size charged for the fanout tables and bookkeeping
// of one index, whatever its object count.
const packIndexFixedSize = 4 << 10

// packIndexBucketSize is the size charged for the three slice headers of one
// fanout bucket.
const packIndexBucketSize = 72

// sharedPackIndexes holds the indexes of recently read packs for every Store in
// the process. A Store lives for one read of a repository, and the metadata
// block of a small pack contains the whole pack, so without this cache each
// read would load most of the repository to find one object.
var sharedPackIndexes = newPackIndexCache(packIndexCacheLimit)

// packIndexCache retains decoded pack indexes by the ref of the metadata block
// they came from, and drops the least recently used ones past its limit. A ref
// names immutable content, so an entry never goes stale, and a pack in another
// Space cannot supply the index of this one by claiming its checksum.
type packIndexCache struct {
	// limit is the most index bytes the cache retains.
	limit int
	// mtx guards the fields below.
	mtx sync.Mutex
	// entries locates each index in recent.
	entries map[block.RefKey]*list.Element
	// recent orders *packIndexCacheEntry values from newest to oldest.
	recent *list.List
	// size is the total size of the retained entries in bytes.
	size int
}

// packIndexCacheEntry is one retained index.
type packIndexCacheEntry struct {
	// key identifies the pack's metadata block.
	key block.RefKey
	// idx is the decoded index. Its tables are never written.
	idx *idxfile.MemoryIndex
	// size is the number of bytes charged for idx.
	size int
}

// newPackIndexCache constructs a cache that retains up to limit index bytes.
func newPackIndexCache(limit int) *packIndexCache {
	return &packIndexCache{
		limit:   limit,
		entries: make(map[block.RefKey]*list.Element),
		recent:  list.New(),
	}
}

// get returns the index of the pack whose metadata block is at key, or nil. The
// caller owns the returned index, which shares the cached tables.
func (c *packIndexCache) get(key block.RefKey) *idxfile.MemoryIndex {
	// Mark the entry as recently used while holding the lock.
	c.mtx.Lock()
	elem := c.entries[key]
	if elem == nil {
		c.mtx.Unlock()
		return nil
	}
	c.recent.MoveToFront(elem)
	idx := elem.Value.(*packIndexCacheEntry).idx
	c.mtx.Unlock()
	return sharePackIndex(idx)
}

// put retains the tables of idx for the pack whose metadata block is at key.
func (c *packIndexCache) put(key block.RefKey, idx *idxfile.MemoryIndex) {
	// Leave out an index that would evict every other one.
	size := packIndexSize(idx)
	if size > c.limit {
		return
	}

	// Keep the first copy when two Stores decoded the same pack.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.entries[key] != nil {
		return
	}
	entry := &packIndexCacheEntry{key: key, idx: sharePackIndex(idx), size: size}
	c.entries[key] = c.recent.PushFront(entry)
	c.size += size

	// Drop the least recently used indexes past the limit.
	for c.size > c.limit {
		oldest := c.recent.Remove(c.recent.Back()).(*packIndexCacheEntry)
		delete(c.entries, oldest.key)
		c.size -= oldest.size
	}
}

// packIndexSize returns the bytes to charge for the tables of idx.
func packIndexSize(idx *idxfile.MemoryIndex) int {
	size := packIndexFixedSize + len(idx.Offset64)
	for i := range idx.Names {
		size += packIndexBucketSize + len(idx.Names[i]) + len(idx.Offset32[i]) + len(idx.CRC32[i])
	}
	return size
}

// sharePackIndex returns an index over the tables of idx. MemoryIndex records
// every offset it resolves in a map of its own, so sharing one across Stores
// would grow that map for the life of the process.
func sharePackIndex(idx *idxfile.MemoryIndex) *idxfile.MemoryIndex {
	// Name the same pack and index file.
	shared := idxfile.NewMemoryIndex(idx.PackfileChecksum.Size())
	shared.Version = idx.Version
	shared.PackfileChecksum = idx.PackfileChecksum
	shared.IdxChecksum = idx.IdxChecksum

	// Point at the same object tables, which a decoded index never writes.
	shared.Fanout = idx.Fanout
	shared.FanoutMapping = idx.FanoutMapping
	shared.Names = idx.Names
	shared.Offset32 = idx.Offset32
	shared.CRC32 = idx.CRC32
	shared.Offset64 = idx.Offset64
	return shared
}
