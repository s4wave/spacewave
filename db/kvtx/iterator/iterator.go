package kvtx_iterator

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/tidwall/btree"
)

// TODO: avoid using Iterator and remove Iterator wherever possible.

// Ops are tx ops.
type Ops interface {
	// Get returns values for a key.
	Get(ctx context.Context, key []byte) (data []byte, found bool, err error)
	// ScanPrefixKeys iterates over keys only with a prefix.
	ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error
}

// OrderedOps are Ops that scan keys in key order from a position.
//
// Iterator streams over OrderedOps with one bounded seek per step, holding one
// key at a time. Ops that cannot scan in order implement only Ops, and the
// Iterator collects and sorts their keys instead.
type OrderedOps interface {
	Ops
	// ScanPrefixKeysOrdered calls cb with each key with the prefix in
	// ascending order, or descending if reverse, until cb returns false or an
	// error.
	//
	// Ascending it starts at the first key >= from, descending at the last
	// key <= from. A nil from starts at the first (reverse: last) key with the
	// prefix. The cost must scale with the keys visited, not the keys stored.
	// The key is only valid during cb.
	ScanPrefixKeysOrdered(ctx context.Context, prefix, from []byte, reverse bool, cb func(key []byte) (more bool, err error)) error
}

// Iterator implements the KVTX Iterator interface over Ops.
//
// With OrderedOps it streams, seeking once per step and holding one key. With
// Ops that cannot scan in order, it scans every key under the prefix into an
// in-memory tree set on first use, which costs memory and time to the first
// key proportional to the prefix. It fills the Iterator interface for stores
// that do not support ordered iteration.
//
// Note: iterator is tested in store/kvtx/inmem.
type Iterator struct {
	ctx context.Context
	s   Ops
	// ordered is s when it implements OrderedOps, selecting streaming.
	ordered OrderedOps
	err     error
	// TODO: support unsorted iteration
	// sort   bool
	rev    bool
	oob    bool
	prefix []byte
	val    []byte
	// inited is set once Initialize has run.
	inited bool

	// cur is the current key when streaming with OrderedOps.
	cur []byte

	// keys holds every key under the prefix when the Ops are not OrderedOps,
	// which cannot be iterated in order, so the keys are sorted here.
	// keys is nil until Initialize is called.
	keys *btree.BTreeG[[]byte]
	ki   btree.IterG[[]byte]
}

// NewIterator constructs a new iterator. Initial key fetch is deferred to the
// first Next() call.
func NewIterator(ctx context.Context, s Ops, prefix []byte, sort, reverse bool) *Iterator {
	ordered, _ := s.(OrderedOps)
	return &Iterator{
		ctx:     ctx,
		s:       s,
		ordered: ordered,
		rev:     reverse,
		// TODO sort:   sort,
		prefix: prefix,
	}
}

// Initialize intializes the iterator. It positions on the first key when
// streaming, or fetches all keys into memory otherwise.
func (i *Iterator) Initialize() (skipNext bool, err error) {
	// Reuse the initialized state or its recorded scan error.
	if i.inited || i.err != nil {
		return false, i.err
	}
	i.inited = true

	// Stream from the first key when the Ops can scan in order.
	if i.ordered != nil {
		return true, i.position(nil, false)
	}

	// Always use forward comparison for the tree
	less := func(a, b []byte) bool { return bytes.Compare(a, b) < 0 }
	keys := btree.NewBTreeGOptions(less, btree.Options{
		NoLocks: true,
	})

	// Build the items list with prefix filtering
	err = i.s.ScanPrefixKeys(i.ctx, i.prefix, func(key []byte) error {
		if len(i.prefix) != 0 && !bytes.HasPrefix(key, i.prefix) {
			return nil
		}
		keys.Set(bytes.Clone(key))
		return nil
	})
	i.keys = keys
	i.err = err
	if err != nil {
		return false, err
	}
	i.ki = keys.Iter()

	// Start before first/after last item depending on direction
	if i.rev {
		i.oob = !i.ki.Last()
	} else {
		i.oob = !i.ki.First()
	}
	return true, nil
}

// position moves a streaming iterator to the first key at or after from in
// the iteration direction, or after it if skipFrom, and marks it out of bounds
// when there is none.
func (i *Iterator) position(from []byte, skipFrom bool) error {
	// Take the first key of an ordered scan, skipping from when asked.
	var found bool
	err := i.ordered.ScanPrefixKeysOrdered(i.ctx, i.prefix, from, i.rev, func(key []byte) (bool, error) {
		// Skip the key being moved past.
		if skipFrom && bytes.Equal(key, from) {
			return true, nil
		}

		// Keep the first key at the position and stop the scan.
		i.cur = append(i.cur[:0], key...)
		found = true
		return false, nil
	})
	if err != nil {
		i.err = err
		i.oob = true
		return err
	}
	i.oob = !found
	return nil
}

// Seek moves the iterator to the first key >= the provided key (or <= in reverse mode).
// Pass nil to seek to the beginning (or end if reversed).
func (i *Iterator) Seek(k []byte) error {
	// Initialize the iterator and discard the previously cached value.
	if _, err := i.Initialize(); err != nil {
		return err
	}
	i.val = nil

	// Seek the ordered scan directly when streaming.
	if i.ordered != nil {
		if len(k) == 0 {
			return i.position(nil, false)
		}
		return i.position(k, false)
	}

	// Position an empty-key seek at the traversal boundary.
	if len(k) == 0 {
		if i.rev {
			i.oob = !i.ki.Last()
		} else {
			i.oob = !i.ki.First()
		}
		return nil
	}

	// Binary search for the key
	valid := i.ki.Seek(k)

	// Adjust reverse seeks to the greatest key at or below the target.
	if i.rev {
		// In reverse mode:
		// If the iterator found an exact match, stay there
		// If the iterator found a greater key instead, move back one
		if valid {
			if bytes.Compare(i.ki.Item(), k) > 0 {
				valid = i.ki.Prev()
			}
		} else {
			// If the iterator passed the end, move to the last
			// item
			valid = i.ki.Last()
		}
	}

	// Mark the iterator out of bounds when the seek found no item.
	i.oob = !valid

	// Check if the key matches the iterator's prefix constraint.
	if valid && len(i.prefix) != 0 {
		key := i.ki.Item()
		if !bytes.HasPrefix(key, i.prefix) {
			i.oob = true
		}
	}

	return nil
}

// Next moves the iterator to the next item.
func (i *Iterator) Next() bool {
	// Initialize the iterator before advancing its position.
	skipNext, err := i.Initialize()
	if i.oob || err != nil {
		return false
	}

	// Discard the cached value and advance in the configured direction.
	i.val = nil
	if i.ordered != nil {
		if !skipNext {
			// Seek past the current key; cur is reused by position, so copy it.
			_ = i.position(bytes.Clone(i.cur), true)
		}
		return i.Valid()
	}
	if !skipNext {
		var valid bool
		if i.rev {
			valid = i.ki.Prev()
		} else {
			valid = i.ki.Next()
		}
		i.oob = !valid
	}
	return i.Valid()
}

// Err returns an error that invalidated iterator.
// If Err is not nil then Valid must return false.
func (i *Iterator) Err() error {
	return i.err
}

// Valid returns whether the iterator is positioned on a valid item or not.
func (i *Iterator) Valid() bool {
	return i.err == nil && !i.oob && i.inited
}

// Key returns the current key.
func (i *Iterator) Key() []byte {
	if _, err := i.Initialize(); err != nil {
		return nil
	}
	if i.oob {
		return nil
	}
	if i.ordered != nil {
		return i.cur
	}
	return i.ki.Item()
}

// Value returns the current value.
func (i *Iterator) Value() ([]byte, error) {
	if _, err := i.Initialize(); err != nil {
		return nil, err
	}
	if i.oob {
		return nil, nil
	}
	if len(i.val) != 0 {
		return i.val, nil
	}
	return i.ValueCopy(nil) // sets i.val internally
}

// ValueCopy copies the key to the given byte slice and returns it.
// If the slice is not big enough (cap), it must create a new one and return it.
// Always returns a new copy (does not cache between calls).
func (i *Iterator) ValueCopy(bt []byte) ([]byte, error) {
	// Require a valid iterator position before reading its value.
	if _, err := i.Initialize(); err != nil {
		return nil, err
	}
	if i.oob {
		return nil, nil
	}

	// Reuse the cached value or fetch it from the transaction.
	var err error
	var val []byte
	if len(i.val) != 0 {
		val = i.val
	} else {
		var found bool
		val, found, err = i.s.Get(i.ctx, i.Key())
		if err != nil {
			return nil, err
		}
		if !found {
			val = nil
		}
		i.val = val
	}

	// Return an empty destination when the transaction value is empty.
	if len(val) == 0 {
		return bt[:0], nil
	}
	return append(bt[:0], val...), nil
}

// Close releases the resources associated with the iterator.
func (i *Iterator) Close() {
	// Invalidate the iterator.
	if i.err == nil {
		i.err = context.Canceled
	}
	i.oob = true

	// Drop the cached value, key and collected keys.
	i.val = nil
	i.keys = nil
	i.cur = nil
}

// _ is a type assertion
var _ kvtx.Iterator = (*Iterator)(nil)
