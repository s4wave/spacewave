package kvtx_txcache

import (
	"bytes"
	"context"
	"slices"

	"github.com/tidwall/btree"
)

// scanItem is one key a scan delivers, with its value unless the scan reads
// keys alone.
type scanItem struct {
	key, value []byte
}

// scanUnderlying scans the underlying store's keys with the prefix, with nil
// values when keysOnly is set. cb must not retain the key or value.
func (t *TXCache) scanUnderlying(ctx context.Context, prefix []byte, keysOnly bool, cb func(key, value []byte) error) error {
	if !keysOnly {
		return t.underlying.ScanPrefix(ctx, prefix, cb)
	}
	return t.underlying.ScanPrefixKeys(ctx, prefix, func(key []byte) error {
		return cb(key, nil)
	})
}

// scanPrefixSorted implements ScanPrefix sorted.
func (t *TXCache) scanPrefixSorted(ctx context.Context, prefix []byte, keysOnly bool, cb func(key, value []byte) error) error {
	// Collect underlying prefix values that the transaction cache leaves visible.
	var search cacheItem
	var vals []scanItem
	err := t.scanUnderlying(ctx, prefix, keysOnly, func(key, value []byte) error {
		// Exclude underlying keys deleted or replaced by pending cache changes.
		search.key = key
		if _, removed := t.remove.Get(&search); removed {
			return nil
		}
		if _, overridden := t.set.Get(&search); overridden {
			return nil
		}

		// Retain copies of the visible underlying key and value for sorted delivery.
		vals = append(vals, scanItem{
			key:   bytes.Clone(key),
			value: bytes.Clone(value),
		})
		return nil
	})
	if err != nil {
		return err
	}

	// Collect pending cache values within the requested prefix. A pending key
	// is never also removed.
	t.set.Ascend(&cacheItem{key: prefix}, func(item *cacheItem) bool {
		if !bytes.HasPrefix(item.key, prefix) {
			return false
		}
		vals = append(vals, scanItem{key: item.key, value: item.val})
		return true
	})

	// Deliver the combined transaction values in key order, dropping each from
	// the buffer once delivered.
	slices.SortFunc(vals, func(a, b scanItem) int {
		return bytes.Compare(a.key, b.key)
	})
	for i, val := range vals {
		if err := cb(val.key, val.value); err != nil {
			return err
		}
		vals[i] = scanItem{}
	}
	return nil
}

// scanPrefixUnsorted implements ScanPrefix unsorted.
func (t *TXCache) scanPrefixUnsorted(ctx context.Context, prefix []byte, keysOnly bool, cb func(key, value []byte) error) error {
	// Snapshot the pending changes, so the callback may write to the cache.
	// Writing to the live trees inside Ascend would deadlock on their lock.
	t.mtx.RLock()
	snapRemove := t.remove.Copy()
	snapSet := t.set.Copy()
	t.mtx.RUnlock()

	// Deliver underlying prefix keys with pending deletes and writes applied,
	// keeping the pending keys delivered.
	seen := btree.NewBTreeG(cacheItemLess)
	err := t.scanUnderlying(ctx, prefix, keysOnly, func(key, value []byte) error {
		searchItem := &cacheItem{key: key}
		if _, removed := snapRemove.Get(searchItem); removed {
			return nil
		}
		if item, overridden := snapSet.Get(searchItem); overridden {
			seen.Set(item)
			return cb(key, item.val)
		}
		return cb(key, value)
	})
	if err != nil {
		return err
	}

	// Deliver pending prefix keys absent from the underlying scan. A pending
	// key is never also removed.
	snapSet.Ascend(&cacheItem{key: prefix}, func(item *cacheItem) bool {
		if !bytes.HasPrefix(item.key, prefix) {
			return false
		}
		if _, ok := seen.Get(item); ok {
			return true
		}
		err = cb(item.key, item.val)
		return err == nil
	})
	return err
}
