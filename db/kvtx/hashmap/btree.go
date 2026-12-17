package hashmap

import (
	"bytes"
	"context"

	kvtx_iterator "github.com/s4wave/spacewave/db/kvtx/iterator"
	"github.com/tidwall/btree"
)

// valType represents a key-value pair in the btree.
type valType[V any] struct {
	key []byte
	val V
}

// valTypeLess implements the less function for btree.
// May be called with nil if the caller passes nil for the pivot.
func valTypeLess[V any](a, b *valType[V]) bool {
	var aKey, bKey []byte
	if a != nil {
		aKey = a.key
	}
	if b != nil {
		bKey = b.key
	}
	return bytes.Compare(aKey, bKey) < 0
}

// BTreeMap implements a hash map with a btree.
type BTreeMap[V any] struct {
	tree *btree.BTreeG[*valType[V]]
}

// NewBTreeMap constructs a new hashmap with a btree.
func NewBTreeMap[V any]() *BTreeMap[V] {
	return &BTreeMap[V]{
		tree: btree.NewBTreeG(valTypeLess[V]),
	}
}

// Get looks up an item in the hash map.
func (m *BTreeMap[V]) Get(ctx context.Context, key []byte) (val V, ok bool, err error) {
	item := &valType[V]{key: key}
	if found, exists := m.tree.Get(item); exists {
		return found.val, true, nil
	}
	return val, false, nil
}

// Size returns the number of keys in the map.
func (m *BTreeMap[V]) Size(ctx context.Context) (uint64, error) {
	return uint64(m.tree.Len()), nil //nolint:gosec
}

// Set sets an item in the hash map.
func (m *BTreeMap[V]) Set(ctx context.Context, key []byte, value V) error {
	item := &valType[V]{
		key: bytes.Clone(key),
		val: value,
	}
	m.tree.Set(item)
	return nil
}

// Delete deletes an item from the hash map.
func (m *BTreeMap[V]) Delete(ctx context.Context, key []byte) error {
	item := &valType[V]{key: key}
	m.tree.Delete(item)
	return nil
}

// Exists checks if an item exists in the hash map.
func (m *BTreeMap[V]) Exists(ctx context.Context, key []byte) (bool, error) {
	item := &valType[V]{key: key}
	_, exists := m.tree.Get(item)
	return exists, nil
}

// Iterate iterates over the hashmap.
//
// Iterator (might) not include items added during iteration.
//
// WARNING: Do not modify the btree (Set/Delete) during iteration because
// modifying the btree will deadlock. Instead, collect the items to modify
// during iteration and modify them afterwards.
func (m *BTreeMap[V]) Iterate(ctx context.Context, cb func(ctx context.Context, key []byte, value V) error) error {
	return m.IteratePrefix(ctx, nil, cb)
}

// IteratePrefix seeks to the first matching key and stops after the prefix.
// Callbacks run under the tree's read lock and must not mutate the map.
func (m *BTreeMap[V]) IteratePrefix(ctx context.Context, prefix []byte, cb func(ctx context.Context, key []byte, value V) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var result error
	m.tree.Ascend(&valType[V]{key: prefix}, func(item *valType[V]) bool {
		if result = ctx.Err(); result != nil || !bytes.HasPrefix(item.key, prefix) {
			return false
		}
		result = cb(ctx, item.key, item.val)
		return result == nil
	})
	return result
}

// ScanPrefixKeysOrdered visits keys with the prefix in key order, descending
// if reverse, starting at the first key >= from (reverse: <= from) or at the
// first (reverse: last) key with the prefix if from is nil. It stops when cb
// returns false or an error. The cost is one seek plus the keys visited.
// Callbacks run under the tree's read lock and must not mutate the map.
func (m *BTreeMap[V]) ScanPrefixKeysOrdered(ctx context.Context, prefix, from []byte, reverse bool, cb func(key []byte) (bool, error)) error {
	// Stop early if the context is already canceled.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Seek to the start position and visit keys in order.
	var result error
	kvtx_iterator.ScanTreePrefix(
		m.tree,
		func(key []byte) *valType[V] { return &valType[V]{key: key} },
		func(item *valType[V]) []byte { return item.key },
		prefix, from, reverse,
		func(item *valType[V]) bool {
			// Stop on cancellation before visiting the key.
			if result = ctx.Err(); result != nil {
				return false
			}

			// Deliver the key and stop when cb declines or fails.
			var more bool
			more, result = cb(item.key)
			return more && result == nil
		},
	)
	return result
}

// _ is a type assertion
var (
	_ Hashmap[any]      = (*BTreeMap[any])(nil)
	_ OrderedKeyScanner = (*BTreeMap[any])(nil)
)
