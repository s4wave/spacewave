package kvtx_iterator

import (
	"bytes"

	"github.com/tidwall/btree"
)

// PrefixEnd returns the smallest key greater than every key with prefix, or
// nil if there is none (an empty prefix or one made only of 0xff bytes).
func PrefixEnd(prefix []byte) []byte {
	for i := len(prefix) - 1; i >= 0; i-- {
		if prefix[i] != 0xff {
			end := bytes.Clone(prefix[:i+1])
			end[i]++
			return end
		}
	}
	return nil
}

// ScanTreePrefix visits the items of an ordered tree whose key has prefix, in
// key order, until cb returns false.
//
// Forward, it starts at the first key >= from. Reverse, it starts at the last
// key <= from. A nil from starts at the first (reverse: last) key with the
// prefix. The cost is one seek plus the items visited, not the tree size.
//
// pivotOf builds a search item for a key, and keyOf returns an item's key.
func ScanTreePrefix[T any](
	tree *btree.BTreeG[T],
	pivotOf func(key []byte) T,
	keyOf func(item T) []byte,
	prefix, from []byte,
	reverse bool,
	cb func(item T) bool,
) {
	// Walk forward from the larger of the prefix and from.
	if !reverse {
		start := prefix
		if len(from) != 0 && bytes.Compare(from, prefix) > 0 {
			start = from
		}
		tree.Ascend(pivotOf(start), func(item T) bool {
			return bytes.HasPrefix(keyOf(item), prefix) && cb(item)
		})
		return
	}

	// Walk the visitor in reverse until the keys fall below the prefix.
	visit := func(item T) bool {
		key := keyOf(item)
		if bytes.HasPrefix(key, prefix) {
			return cb(item)
		}
		// Keys above the prefix range are skipped; keys below end the walk.
		return bytes.Compare(key, prefix) > 0
	}
	switch {
	case len(from) != 0 && bytes.HasPrefix(from, prefix):
		tree.Descend(pivotOf(from), visit)
	case len(from) != 0 && bytes.Compare(from, prefix) < 0:
		// Every key with the prefix is above from.
	default:
		// Start from the end of the prefix range.
		if end := PrefixEnd(prefix); end != nil {
			tree.Descend(pivotOf(end), visit)
		} else {
			tree.Reverse(visit)
		}
	}
}
