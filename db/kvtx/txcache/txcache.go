package kvtx_txcache

import (
	"bytes"
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/tidwall/btree"
)

// TODO: check for concurrent access issues

// TXCache overlays an in-memory map over a kvtx transaction to buffer changes
// for a transaction. Used for databases that do not support transactions, to
// buffer the changes in-memory until the tx Commit() is called.
//
// Call BuildOps() to return a sorted list of operations (add/remove). Discard the
// TXCache to clear it / reset it.
type TXCache struct {
	mtx        sync.RWMutex
	underlying kvtx.TxOps
	sortScan   bool
	set        *btree.BTreeG[*cacheItem]
	remove     *btree.BTreeG[*cacheItem]
}

// cacheItem represents an item in the cache.
type cacheItem struct {
	key []byte
	val []byte
}

// cacheItemLess implements the less function for cacheItem comparison.
// may be called with nil if the caller passes nil for the pivot.
func cacheItemLess(a, b *cacheItem) bool {
	var aKey, bKey []byte
	if a != nil {
		aKey = a.key
	}
	if b != nil {
		bKey = b.key
	}
	return bytes.Compare(aKey, bKey) < 0
}

// Less implements btree.Item interface.
func (c *cacheItem) Less(than *cacheItem) bool {
	return cacheItemLess(c, than)
}

// NewTXCache implements the transaction cache in-memory.
// if sortScan is set, ScanPrefix results will be sorted (costs memory).
func NewTXCache(underlying kvtx.TxOps, sortScan bool) *TXCache {
	return &TXCache{
		underlying: underlying,
		set:        btree.NewBTreeG[*cacheItem](cacheItemLess),
		remove:     btree.NewBTreeG[*cacheItem](cacheItemLess),
		sortScan:   sortScan,
	}
}

// checkWasRemoved checks if the key was removed.
func checkWasRemoved(tree *btree.BTreeG[*cacheItem], key []byte) bool {
	searchItem := &cacheItem{key: key}
	_, ok := tree.Get(searchItem)
	return ok
}

// checkWasAdded checks if the key was added.
func checkWasAdded(tree *btree.BTreeG[*cacheItem], key []byte) ([]byte, bool) {
	searchItem := &cacheItem{key: key}
	item, ok := tree.Get(searchItem)
	if !ok {
		return nil, false
	}
	return item.val, true
}

// WasAdded checks if the key is in the added map.
func (t *TXCache) WasAdded(key []byte) ([]byte, bool) {
	if checkWasRemoved(t.remove, key) {
		return nil, false
	}
	return checkWasAdded(t.set, key)
}

// WasRemoved checks if the key is in the tombstone map.
func (t *TXCache) WasRemoved(key []byte) bool {
	searchItem := &cacheItem{key: key}
	_, ok := t.remove.Get(searchItem)
	return ok
}

// Get returns values for a key.
func (t *TXCache) Get(ctx context.Context, key []byte) (data []byte, found bool, err error) {
	// Require a nonempty transaction key before reading the cache.
	if len(key) == 0 {
		return nil, false, kvtx.ErrEmptyKey
	}

	// Capture the pending transaction trees under the cache lock.
	t.mtx.RLock()
	snapRemove := t.remove
	snapSet := t.set
	t.mtx.RUnlock()

	// Resolve pending deletes and writes before reading the underlying transaction.
	if checkWasRemoved(snapRemove, key) {
		return nil, false, nil
	}
	if val, ok := checkWasAdded(snapSet, key); ok {
		return val, true, nil
	}
	return t.underlying.Get(ctx, key)
}

// GetBatch returns values for multiple keys.
func (t *TXCache) GetBatch(ctx context.Context, keys [][]byte) ([][]byte, []bool, error) {
	// Capture the pending transaction trees for the batch lookup.
	t.mtx.RLock()
	snapRemove := t.remove
	snapSet := t.set
	t.mtx.RUnlock()

	// Resolve cached batch results and retain the keys needing underlying reads.
	values := make([][]byte, len(keys))
	found := make([]bool, len(keys))
	missingKeys := make([][]byte, 0, len(keys))
	missingIndexes := make([]int, 0, len(keys))
	for i, key := range keys {
		if len(key) == 0 {
			return nil, nil, kvtx.ErrEmptyKey
		}
		if checkWasRemoved(snapRemove, key) {
			continue
		}
		if val, ok := checkWasAdded(snapSet, key); ok {
			values[i] = val
			found[i] = true
			continue
		}
		missingKeys = append(missingKeys, key)
		missingIndexes = append(missingIndexes, i)
	}
	if len(missingKeys) == 0 {
		return values, found, nil
	}

	// Read the uncached keys together from the underlying transaction.
	missingValues, missingFound, err := kvtx.GetBatch(ctx, t.underlying, missingKeys)
	if err != nil {
		return nil, nil, err
	}

	// Merge the underlying batch results into their original request positions.
	for i, index := range missingIndexes {
		values[index] = missingValues[i]
		found[index] = missingFound[i]
	}
	return values, found, nil
}

// Size returns the number of keys in the store after applying the tx changes.
//
// Checks each pending set and delete against the underlying store, so the cost
// scales with the number of pending changes.
func (t *TXCache) Size(ctx context.Context) (uint64, error) {
	// Hold the pending changes while reading the underlying transaction size.
	t.mtx.RLock()
	defer t.mtx.RUnlock()
	n, err := t.underlying.Size(ctx)
	if err != nil {
		return 0, err
	}

	// Count pending writes whose keys are absent from the underlying transaction.
	t.set.Scan(func(item *cacheItem) bool {
		var exists bool
		exists, err = t.underlying.Exists(ctx, item.key)
		if err == nil && !exists {
			n++
		}
		return err == nil
	})
	if err != nil {
		return 0, err
	}

	// Subtract pending deletes whose keys exist in the underlying transaction.
	t.remove.Scan(func(item *cacheItem) bool {
		var exists bool
		exists, err = t.underlying.Exists(ctx, item.key)
		if err == nil && exists && n != 0 {
			n--
		}
		return err == nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Set sets the value of a key.
// The value will not be committed until Commit is called.
func (t *TXCache) Set(ctx context.Context, key, value []byte) error {
	// Require a nonempty transaction key before buffering a write.
	if len(key) == 0 {
		return kvtx.ErrEmptyKey
	}

	// Replace the key tombstone with a buffered copy of the new value.
	t.mtx.Lock()
	searchItem := &cacheItem{key: key}
	t.remove.Delete(searchItem)
	t.set.Set(&cacheItem{
		key: bytes.Clone(key),
		val: bytes.Clone(value),
	})
	t.mtx.Unlock()
	return nil
}

// Delete deletes a key.
// The deletion will not be committed until Commit is called.
// Not found should not return an error.
func (t *TXCache) Delete(ctx context.Context, key []byte) error {
	// Require a nonempty transaction key before buffering a delete.
	if len(key) == 0 {
		return kvtx.ErrEmptyKey
	}

	// Replace the buffered value with a copied key tombstone.
	t.mtx.Lock()
	searchItem := &cacheItem{key: key}
	t.set.Delete(searchItem)
	t.remove.Set(&cacheItem{key: bytes.Clone(key)})
	t.mtx.Unlock()
	return nil
}

// ScanPrefix iterates over keys with a prefix.
//
// To enforce ordering, it builds a set in memory, sorts, then operates. The
// scan sees the pending changes as they were when it began, and the callback
// may change them.
func (t *TXCache) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	return t.scanPrefix(ctx, prefix, false, cb)
}

// ScanPrefixKeys iterates over keys with a prefix, as ScanPrefix does, and
// loads no values.
func (t *TXCache) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	return t.scanPrefix(ctx, prefix, true, func(key, _ []byte) error {
		return cb(key)
	})
}

// scanPrefix scans in the cache's order.
func (t *TXCache) scanPrefix(ctx context.Context, prefix []byte, keysOnly bool, cb func(key, value []byte) error) error {
	if t.sortScan {
		return t.scanPrefixSorted(ctx, prefix, keysOnly, cb)
	}
	return t.scanPrefixUnsorted(ctx, prefix, keysOnly, cb)
}

// Iterate returns an iterator with a given key prefix.
//
// Should always return non-nil, with error field filled if necessary.
// Iterates in sorted order, reverse reverses the key iteration.
func (t *TXCache) Iterate(ctx context.Context, prefix []byte, sort, reverse bool) kvtx.Iterator {
	return newMergeIterator(ctx, t, prefix, reverse)
}

// Exists checks if a key exists.
func (t *TXCache) Exists(ctx context.Context, key []byte) (bool, error) {
	// Require a nonempty transaction key before checking its presence.
	if len(key) == 0 {
		return false, kvtx.ErrEmptyKey
	}

	// Capture the pending transaction trees under the cache lock.
	t.mtx.RLock()
	snapRemove := t.remove
	snapSet := t.set
	t.mtx.RUnlock()

	// Resolve pending key changes before checking the underlying transaction.
	searchItem := &cacheItem{key: key}
	if _, ok := snapRemove.Get(searchItem); ok {
		return false, nil
	}
	if _, ok := snapSet.Get(searchItem); ok {
		return true, nil
	}
	return t.underlying.Exists(ctx, key)
}

// _ is a type assertion
var _ kvtx.TxOps = (*TXCache)(nil)
