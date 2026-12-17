package kvtx_txcache

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_iterator "github.com/s4wave/spacewave/db/kvtx/iterator"
	"github.com/tidwall/btree"
)

// mergeIterator iterates the keys visible through a TXCache in key order.
//
// It merges the underlying transaction's own sorted iterator with the pending
// writes in the cache, skipping underlying keys the cache deleted or replaced.
// It streams: it holds one key from each side and never collects the keys under
// the prefix, so memory and time to the first key do not grow with the prefix.
type mergeIterator struct {
	// ctx is the iterator context.
	ctx context.Context
	// t is the cache being iterated.
	t *TXCache
	// prefix is the key prefix.
	prefix []byte
	// rev iterates in descending key order.
	rev bool

	// inited is set once the first position was taken.
	inited bool
	// err is the error that closed the iterator.
	err error
	// oob is set when the iterator is not on a key.
	oob bool

	// set and remove are snapshots of the pending changes taken at first use.
	set, remove *btree.BTreeG[*cacheItem]
	// under iterates the underlying transaction in the same order.
	under kvtx.Iterator
	// sItem is the pending write at the head of the cache side, if any.
	sItem *cacheItem
	// curSet is set if the current key is the pending write sItem, else it is
	// the underlying key under is on.
	curSet bool
	// curKey is the current key.
	curKey []byte
}

// newMergeIterator constructs a merge iterator over t. The first position is
// taken on first use.
func newMergeIterator(ctx context.Context, t *TXCache, prefix []byte, reverse bool) *mergeIterator {
	return &mergeIterator{ctx: ctx, t: t, prefix: prefix, rev: reverse}
}

// ensure takes the first position if it was not taken. It reports whether it
// did, in which case the iterator already stands on its first key.
func (m *mergeIterator) ensure() bool {
	// Take the first position once.
	if m.inited || m.err != nil {
		return false
	}
	m.inited = true

	// Snapshot the pending changes so later writes do not move this iterator.
	m.t.mtx.RLock()
	m.set = m.t.set.Copy()
	m.remove = m.t.remove.Copy()
	m.t.mtx.RUnlock()

	// Iterate the underlying transaction in the same direction and start at the end.
	m.under = m.t.underlying.Iterate(m.ctx, m.prefix, true, m.rev)
	m.startAt(nil)
	return true
}

// setHead returns the first pending write at or after from in iteration order,
// or after it if strict, within the prefix.
func (m *mergeIterator) setHead(from []byte, strict bool) *cacheItem {
	var found *cacheItem
	kvtx_iterator.ScanTreePrefix(
		m.set,
		func(key []byte) *cacheItem { return &cacheItem{key: key} },
		func(item *cacheItem) []byte { return item.key },
		m.prefix, from, m.rev,
		func(item *cacheItem) bool {
			if strict && bytes.Equal(item.key, from) {
				return true
			}
			found = item
			return false
		},
	)
	return found
}

// startAt positions both sides at the first key at or after k in iteration
// order, or at the start for a nil k.
func (m *mergeIterator) startAt(k []byte) {
	// A key outside the prefix either clamps to the start or runs past the end.
	if len(k) != 0 && !bytes.HasPrefix(k, m.prefix) {
		if (bytes.Compare(k, m.prefix) < 0) == m.rev {
			m.sItem = nil
			m.oob = true
			return
		}
		k = nil
	}

	// Seek the underlying iterator and find the first pending write.
	if err := m.under.Seek(k); err != nil {
		m.err = err
		m.oob = true
		return
	}
	m.sItem = m.setHead(k, false)
	m.settle()
}

// settle skips underlying keys the cache hides, then selects the current key
// as the first of the underlying head and the pending write head.
func (m *mergeIterator) settle() {
	// Skip underlying keys that are deleted or replaced by pending writes.
	for m.under.Valid() {
		key := m.under.Key()
		if _, removed := m.remove.Get(&cacheItem{key: key}); !removed {
			if _, replaced := m.set.Get(&cacheItem{key: key}); !replaced {
				break
			}
		}
		m.under.Next()
	}
	if err := m.under.Err(); err != nil {
		m.err = err
		m.oob = true
		return
	}

	// Select the earlier head in iteration order.
	underValid := m.under.Valid()
	switch {
	case !underValid && m.sItem == nil:
		m.oob = true
		return
	case !underValid:
		m.curSet = true
	case m.sItem == nil:
		m.curSet = false
	default:
		cmp := bytes.Compare(m.under.Key(), m.sItem.key)
		if m.rev {
			cmp = -cmp
		}
		m.curSet = cmp > 0
	}
	m.oob = false
	if m.curSet {
		m.curKey = m.sItem.key
	} else {
		m.curKey = m.under.Key()
	}
}

// Err returns the error that closed the iterator.
func (m *mergeIterator) Err() error {
	if m.err != nil {
		return m.err
	}
	if m.under != nil {
		return m.under.Err()
	}
	return nil
}

// Valid returns whether the iterator is on a key.
func (m *mergeIterator) Valid() bool {
	return m.inited && !m.oob && m.Err() == nil
}

// Key returns the current key.
func (m *mergeIterator) Key() []byte {
	m.ensure()
	if !m.Valid() {
		return nil
	}
	return m.curKey
}

// Value returns the current value.
func (m *mergeIterator) Value() ([]byte, error) {
	// Take the first position and surface any iterator error.
	m.ensure()
	if err := m.Err(); err != nil {
		return nil, err
	}
	if !m.Valid() {
		return nil, nil
	}

	// Read the value from the side that holds the current key.
	if m.curSet {
		return m.sItem.val, nil
	}
	return m.under.Value()
}

// ValueCopy copies the current value into bt and returns it.
func (m *mergeIterator) ValueCopy(bt []byte) ([]byte, error) {
	// Take the first position and surface any iterator error.
	m.ensure()
	if err := m.Err(); err != nil {
		return nil, err
	}
	if !m.Valid() {
		return nil, nil
	}

	// Copy the value from the side that holds the current key.
	if m.curSet {
		return append(bt[:0], m.sItem.val...), nil
	}
	return m.under.ValueCopy(bt)
}

// Next advances to the next key and returns Valid.
func (m *mergeIterator) Next() bool {
	// Stay on the first key if this call took the first position.
	if m.ensure() {
		return m.Valid()
	}
	if m.oob || m.err != nil {
		return false
	}

	// Advance the side that holds the current key.
	if m.curSet {
		m.sItem = m.setHead(m.curKey, true)
	} else {
		m.under.Next()
	}
	m.settle()
	return m.Valid()
}

// Seek moves to the first key >= k, or <= k if reversed. A nil k moves to the
// start.
func (m *mergeIterator) Seek(k []byte) error {
	// Take the first position, then move both sides to k.
	m.ensure()
	if m.err != nil {
		return m.err
	}
	m.startAt(k)
	return m.err
}

// Close closes the iterator.
func (m *mergeIterator) Close() {
	// Invalidate the iterator and drop its current key.
	if m.err == nil {
		m.err = context.Canceled
	}
	m.oob = true
	m.sItem = nil
	m.curKey = nil

	// Close the underlying iterator.
	if m.under != nil {
		m.under.Close()
	}
}

// _ is a type assertion
var _ kvtx.Iterator = (*mergeIterator)(nil)
