package hashmap

import "context"

// Hashmap implements an in-memory key/value store.
//
// Concurrency safe.
type Hashmap[V any] interface {
	// Get looks up an item in the hash map.
	// Returns value, found, error.
	Get(ctx context.Context, key []byte) (V, bool, error)
	// Set sets an item in the hash map.
	Set(ctx context.Context, key []byte, value V) error
	// Size returns the size of the hash map.
	Size(ctx context.Context) (uint64, error)
	// Delete deletes an item from the hash map.
	Delete(ctx context.Context, key []byte) error
	// Exists checks if an item exists in the hash map.
	Exists(ctx context.Context, key []byte) (bool, error)
	// Iterate iterates over the hashmap.
	//
	// Iterator (might) not include items added during iteration.
	Iterate(ctx context.Context, cb func(ctx context.Context, key []byte, value V) error) error
	// IteratePrefix visits only matching keys and stops on cancellation or a
	// callback error. The callback must not mutate the map.
	IteratePrefix(ctx context.Context, prefix []byte, cb func(ctx context.Context, key []byte, value V) error) error
}

// OrderedKeyScanner is implemented by a Hashmap that can scan keys in order
// from a position, so kvtx iterators stream over it instead of collecting
// every key under the prefix.
type OrderedKeyScanner interface {
	// ScanPrefixKeysOrdered visits keys with the prefix in key order,
	// descending if reverse, starting at the first key >= from (reverse: <=
	// from), or at the first (reverse: last) key with the prefix if from is
	// nil. It stops when cb returns false or an error. Callbacks must not
	// mutate the map.
	ScanPrefixKeysOrdered(ctx context.Context, prefix, from []byte, reverse bool, cb func(key []byte) (bool, error)) error
}

// NewHashmap constructs a new hash map of default type.
func NewHashmap[V any]() Hashmap[V] {
	return NewBTreeMap[V]()
}
