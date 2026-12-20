package provider_local

import (
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_fillcache "github.com/s4wave/spacewave/db/block/store/fillcache"
	block_store_memcache "github.com/s4wave/spacewave/db/block/store/memcache"
)

// FillCache takes the copies of the blocks a placed store reads from its
// backend's packs, in place of the account's volume. It must hold only copies
// of blocks the packs hold, so losing it loses nothing.
type FillCache interface {
	// View returns the cache's read side: a read-only store that serves the
	// blocks the cache holds, misses the rest and reports none as existing.
	// The placed store reads it before its local store, so a block the cache
	// holds costs no read of the Volume.
	View() block.StoreOps
	// Reads returns a source that reads lower and copies its hits into the
	// cache. It does not read the cache, which the placed store has read
	// through View already. A nil lower yields a nil source.
	Reads(lower block_store.StoreSource) block_store.StoreSource
}

// fillCaches maps the storage volume ID of an account to the fill cache its
// placed block stores read through, as SetFillCache registered it.
var fillCaches rwMap[string, FillCache]

// SetFillCache gives the placed block stores of the account
// providerID/accountID a fill cache: a block read from the backend's packs is
// copied into cache instead of the account's volume, and later reads find it
// there before the packs. It must be called before the account starts, since
// the account mounts its placed block stores as it starts. A nil cache returns
// the account to filling its volume. The caller keeps cache open while the
// account runs.
func SetFillCache(providerID, accountID string, cache FillCache) {
	id := StorageVolumeID(providerID, accountID)
	if cache == nil {
		fillCaches.Delete(id)
		return
	}
	fillCaches.Store(id, cache)
}

// packFronts maps the storage volume ID of an account to the read-only store
// its placed block stores read before the backend's packs, as SetPackFront
// registered it.
var packFronts rwMap[string, block.StoreOps]

// SetPackFront gives the placed block stores of the account
// providerID/accountID a read-only store to read a block from after the
// account's own store misses and before the fill cache and the backend's
// packs, such as an earlier local copy of the account's blocks. Its hits fill
// nothing, since the store is local already. It must be called before the
// account starts. A nil store removes the front store. The caller keeps the
// front store open while the account runs.
func SetPackFront(providerID, accountID string, front block.StoreOps) {
	id := StorageVolumeID(providerID, accountID)
	if front == nil {
		packFronts.Delete(id)
		return
	}
	packFronts.Store(id, front)
}

// packFront returns the read-only store registered before the packs of the
// block store's account, or nil.
func (t *bstoreTracker) packFront() block.StoreOps {
	id := StorageVolumeID(t.a.GetProviderID(), t.a.GetAccountID())
	if front, ok := packFronts.Load(id); ok {
		return front
	}
	return nil
}

// fillCache returns the fill cache registered for the block store's account,
// or nil.
func (t *bstoreTracker) fillCache() FillCache {
	id := StorageVolumeID(t.a.GetProviderID(), t.a.GetAccountID())
	if cache, ok := fillCaches.Load(id); ok {
		return cache
	}
	return nil
}

// _ are type assertions: the disk and memory fill caches, and the disk
// cache's hand-off.
var (
	_ FillCache   = (*block_store_fillcache.Cache)(nil)
	_ EvictedFill = (*block_store_fillcache.Cache)(nil)
	_ FillCache   = (*block_store_memcache.Cache)(nil)
)
