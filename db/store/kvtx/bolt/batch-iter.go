//go:build !js && !wasip1

package store_kvtx_bolt

import (
	"bytes"
	"slices"

	"github.com/s4wave/spacewave/db/kvtx"
)

// kvEntry is one materialized key/value entry in a merged view.
type kvEntry struct {
	key   []byte
	value []byte
}

// sliceIterator iterates over a materialized set of entries in iteration
// order.
type sliceIterator struct {
	// entries are sorted by key, descending when reverse is set.
	entries []kvEntry
	reverse bool
	idx     int
}

// newSliceIterator constructs an iterator over the entries, which must be
// sorted by key, descending when reverse is set.
func newSliceIterator(entries []kvEntry, reverse bool) *sliceIterator {
	return &sliceIterator{entries: entries, reverse: reverse, idx: -1}
}

// Err returns any error that has closed the iterator.
func (i *sliceIterator) Err() error { return nil }

// Valid returns if the iterator points to a valid entry.
func (i *sliceIterator) Valid() bool {
	return i.idx >= 0 && i.idx < len(i.entries)
}

// Key returns the current entry key, or nil if not valid.
func (i *sliceIterator) Key() []byte {
	if !i.Valid() {
		return nil
	}
	return i.entries[i.idx].key
}

// Value returns the current entry value, or nil if not valid.
func (i *sliceIterator) Value() ([]byte, error) {
	if !i.Valid() {
		return nil, nil
	}
	return i.entries[i.idx].value, nil
}

// ValueCopy copies the value to the given byte slice and returns it.
func (i *sliceIterator) ValueCopy(bt []byte) ([]byte, error) {
	if !i.Valid() {
		return nil, nil
	}
	return append(bt[:0], i.entries[i.idx].value...), nil
}

// Next advances to the next entry and returns Valid.
func (i *sliceIterator) Next() bool {
	if i.idx < len(i.entries) {
		i.idx++
	}
	return i.Valid()
}

// Seek moves the iterator to the first key >= k, or <= k in reverse mode.
// Pass nil to seek to the beginning (or end if reversed).
func (i *sliceIterator) Seek(k []byte) error {
	// Both orders begin at the first entry.
	if len(k) == 0 {
		i.idx = 0
		return nil
	}

	// Find the first entry at or past k in iteration order.
	i.idx, _ = slices.BinarySearchFunc(i.entries, k, func(e kvEntry, k []byte) int {
		if i.reverse {
			return bytes.Compare(k, e.key)
		}
		return bytes.Compare(e.key, k)
	})
	return nil
}

// Close closes the iterator.
func (i *sliceIterator) Close() {
	i.idx = -1
	i.entries = nil
}

// _ is a type assertion.
var _ kvtx.Iterator = (*sliceIterator)(nil)
