package kvtx_block_pagetree

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/tidwall/btree"
)

// Iterator iterates the keys of a page tree transaction in key order. It
// merges the transaction's buffered writes with the stored tree, and sees
// both as they were when it was opened.
//
// A step within a leaf rebuilds the key in place from the entry's shared
// prefix and allocates nothing. A reverse step rebuilds it from the entry's
// restart point, at most 15 entries back.
type Iterator struct {
	ctx context.Context
	t   *Tx
	err error

	// prefix is the key prefix the iterator stays within, and upper is the
	// least key after every key with the prefix, or nil when there is none.
	prefix, upper []byte
	// reverse iterates from the greatest key down.
	reverse bool
	// started is set by the first Seek or Next, valid while the iterator
	// stands on an entry, and closed by Close.
	started, valid, closed bool

	// stored is whether the snapshot has a stored tree.
	stored bool
	// leaves walks the stored tree's leaf pages.
	leaves treeCursor
	// index and key are the stored entry the iterator stands on in the
	// current leaf, while storedValid is set.
	index       int
	key         []byte
	storedValid bool

	// buffered is whether the snapshot has buffered writes.
	buffered bool
	// writes iterates the snapshot of the buffered writes.
	writes btree.IterG[*pending]
	// writesValid is set while writes stands on a buffered write.
	writesValid bool
	// probe is the seek key of writes.
	probe pending

	// onWrite is set when the current entry is the buffered write, and
	// shadowed when the stored entry has the same key.
	onWrite, shadowed bool
}

// NewIterator constructs an iterator over the keys of tx with the prefix.
func NewIterator(ctx context.Context, tx *Tx, prefix []byte, reverse bool) *Iterator {
	// Bind the iterator to the transaction and bound it by the prefix.
	it := &Iterator{ctx: ctx, t: tx, reverse: reverse, prefix: bytes.Clone(prefix), err: ctx.Err()}
	if len(prefix) != 0 {
		it.upper, _ = kvtx.PrefixSuccessor(prefix)
	}

	// Snapshot the stored tree and the buffered writes.
	if tx.reader != nil {
		it.stored = true
		it.leaves = treeCursor{top: *tx.reader, path: make([]frame, 0, tx.root.GetHeight())}
	}
	if writes := tx.buf.snapshot(); writes != nil {
		it.buffered = true
		it.writes = writes.Iter()
	}
	return it
}

// Err returns any error that has closed the iterator.
func (i *Iterator) Err() error {
	return i.err
}

// Valid returns if the iterator points to a valid entry.
func (i *Iterator) Valid() bool {
	return i.err == nil && i.valid
}

// Key returns the current entry key, or nil if not valid. The slice is the
// iterator's own and changes on the next step.
func (i *Iterator) Key() []byte {
	if !i.Valid() {
		return nil
	}
	return i.currentKey()
}

// currentKey returns the key of the entry settle chose.
func (i *Iterator) currentKey() []byte {
	if i.onWrite {
		return i.writes.Item().key
	}
	return i.key
}

// current returns the value of the entry the iterator stands on.
func (i *Iterator) current() valueAt {
	if i.onWrite {
		p := i.writes.Item()
		return valueAt{kind: p.kind, payload: p.payload}
	}
	return pageValue(i.leaves.reader(), i.leaves.page(), i.index)
}

// Value returns the current entry value, or nil if not valid. The caller
// owns the slice.
func (i *Iterator) Value() ([]byte, error) {
	if !i.Valid() {
		return nil, i.err
	}
	return i.t.readValue(i.ctx, i.current())
}

// ValueCopy copies the value to the given byte slice and returns it. An
// inline value is copied straight from its page.
func (i *Iterator) ValueCopy(buf []byte) ([]byte, error) {
	// An iterator on no entry has no value.
	if !i.Valid() {
		return nil, i.err
	}

	// Copy an inline value in place and any other from its fetched bytes.
	v := i.current()
	if v.kind == kindInline {
		return append(buf[:0], v.payload...), nil
	}
	value, err := i.t.readValue(i.ctx, v)
	if err != nil {
		return nil, err
	}
	return append(buf[:0], value...), nil
}

// ValueCursor returns a cursor located at the current value.
func (i *Iterator) ValueCursor() *block.Cursor {
	if !i.Valid() {
		return nil
	}
	return i.t.valueCursor(i.ctx, i.current())
}

// Close closes the iterator.
func (i *Iterator) Close() {
	// Release the snapshot of the buffered writes once.
	if i.buffered && !i.closed {
		i.writes.Release()
	}

	// Leave the iterator invalid.
	i.closed, i.valid = true, false
	i.err = context.Canceled
}

// check returns the error that stops the iterator, recording a canceled
// context.
func (i *Iterator) check() error {
	if i.err == nil {
		i.err = i.ctx.Err()
	}
	return i.err
}

// Next advances to the next entry and returns Valid. The first Next of an
// iterator that was not sought seeks its first entry, and a Next past the
// last entry stays there.
func (i *Iterator) Next() bool {
	// A stopped iterator does not move.
	if i.check() != nil {
		return false
	}

	// Seek the first entry, or stay past the last one.
	if !i.valid {
		if i.started {
			return false
		}
		return i.Seek(nil) == nil && i.Valid()
	}

	// Step past the current entry, and past the stored entry it shadows.
	if !i.onWrite || i.shadowed {
		i.stepStored()
	}
	if i.onWrite {
		i.stepWrites()
	}
	i.settle()
	return i.Valid()
}

// Seek moves the iterator to the first key >= the provided key, or the last
// key <= it in reverse mode. A nil or empty key seeks the first entry in the
// iterator's direction. A failed seek sets Err.
func (i *Iterator) Seek(key []byte) error {
	// A stopped iterator does not move.
	if err := i.check(); err != nil {
		return err
	}
	i.started, i.valid = true, false

	// Seek both sources: forward to the key or the prefix's first key, and
	// in reverse to the key or the prefix's last key.
	switch {
	case !i.reverse:
		if bytes.Compare(key, i.prefix) < 0 {
			key = i.prefix
		}
		i.seekStored(key, false)
		i.seekWrites(key, false)
	case len(key) != 0 && (i.upper == nil || bytes.Compare(key, i.upper) < 0):
		i.seekStored(key, true)
		i.seekWrites(key, true)
	default:
		i.seekEnd()
	}

	// Stand on the first live entry at or past the sought position.
	i.settle()
	return i.err
}

// seekEnd moves both sources to the last key before upper, or to the last
// key of all when the prefix has no upper bound.
func (i *Iterator) seekEnd() {
	// Seek the last key not greater than upper.
	i.seekStored(i.upper, true)
	i.seekWrites(i.upper, true)

	// Step off upper itself, which lacks the prefix.
	if i.storedValid && bytes.Equal(i.key, i.upper) {
		i.stepStored()
	}
	if i.writesValid && bytes.Equal(i.writes.Item().key, i.upper) {
		i.stepWrites()
	}
}

// settle stands the iterator on the next live entry of the two sources at or
// past their positions, in the iterator's direction. A buffered write hides
// the stored entry with its key, and a buffered removal hides it entirely. It
// ends at the first key without the prefix, so a scan never walks the removals
// buffered past its range.
func (i *Iterator) settle() {
	i.valid = false
	for i.err == nil {
		// Both sources exhausted ends the iteration.
		if !i.storedValid && !i.writesValid {
			return
		}

		// Take the source whose key comes first. The buffered write wins
		// a tie and shadows the stored entry.
		order := -1
		if i.writesValid {
			order = 1
			if i.storedValid {
				order = bytes.Compare(i.key, i.writes.Item().key)
				if i.reverse {
					order = -order
				}
			}
		}
		i.onWrite, i.shadowed = order >= 0, order == 0

		// End at the first key without the prefix. Keys are visited in order,
		// so none after it has the prefix.
		if !bytes.HasPrefix(i.currentKey(), i.prefix) {
			return
		}

		// Pass over a removal and the stored entry it hides.
		if i.onWrite && i.writes.Item().del {
			if i.shadowed {
				i.stepStored()
			}
			i.stepWrites()
			continue
		}

		// Stand on the entry.
		i.valid = true
		return
	}
}

// seekStored moves the stored position to the first key not less than key,
// or with le to the last key not greater than key. An empty key is the start
// of the tree, or with le its end.
func (i *Iterator) seekStored(key []byte, le bool) {
	// A snapshot without a stored tree has no stored entry.
	i.storedValid = false
	if !i.stored {
		return
	}

	// Move to the leaf that covers the key, or to the edge leaf.
	var err error
	switch {
	case len(key) != 0:
		err = i.leaves.seek(i.ctx, key)
	case le:
		err = i.leaves.last(i.ctx)
	default:
		err = i.leaves.first(i.ctx)
	}
	if err != nil {
		i.err = err
		return
	}

	// Find the entry in the leaf. A key past the leaf's entries on the
	// sought side is in the neighbouring leaf.
	page := i.leaves.page()
	index, found := 0, false
	switch {
	case len(key) != 0:
		index, found = page.search(key)
	case le:
		index, found = page.Len()-1, true
	}
	if le && !found {
		index--
	}
	i.standStored(index)
}

// standStored stands the stored position on entry index of the current leaf.
// An index before the leaf's first entry stands on the last entry of the
// preceding leaf, and one past its last entry on the first of the following.
func (i *Iterator) standStored(index int) {
	// Move to the neighbouring leaf for an index off either end.
	page := i.leaves.page()
	var more bool
	var err error
	switch {
	case index < 0:
		if more, err = i.leaves.prev(i.ctx); more && err == nil {
			page = i.leaves.page()
			index = page.Len() - 1
		}
	case index >= page.Len():
		if more, err = i.leaves.next(i.ctx); more && err == nil {
			page = i.leaves.page()
			index = 0
		}
	default:
		more = true
	}

	// Record a failed read, or the end of the tree.
	i.storedValid = more && err == nil
	if err != nil {
		i.err = err
	}
	if !i.storedValid {
		return
	}

	// Build the entry's key from its restart point.
	i.index = index
	i.key = page.appendKey(i.key, index)
}

// stepStored moves the stored position one entry in the iterator's
// direction.
func (i *Iterator) stepStored() {
	// A reverse step and a step off the leaf rebuild the key.
	page := i.leaves.page()
	if i.reverse || i.index+1 >= page.Len() {
		step := 1
		if i.reverse {
			step = -1
		}
		i.standStored(i.index + step)
		return
	}

	// A forward step within the leaf extends the shared prefix in place.
	i.index++
	i.key = page.nextKey(i.key, i.index)
}

// seekWrites moves the buffered position to the first write whose key is not
// less than key, or with le to the last write whose key is not greater. An
// empty key is the start of the writes, or with le their end.
func (i *Iterator) seekWrites(key []byte, le bool) {
	// A snapshot without buffered writes has no buffered entry.
	i.writesValid = false
	if !i.buffered {
		return
	}

	// An empty key seeks an end of the writes.
	if len(key) == 0 {
		if le {
			i.writesValid = i.writes.Last()
		} else {
			i.writesValid = i.writes.First()
		}
		return
	}

	// Seek the first write at or after the key. In reverse, a write after
	// the key steps back, and a key after every write is the last one.
	i.probe.key = key
	i.writesValid = i.writes.Seek(&i.probe)
	i.probe.key = nil
	switch {
	case !le:
	case !i.writesValid:
		i.writesValid = i.writes.Last()
	case !bytes.Equal(i.writes.Item().key, key):
		i.writesValid = i.writes.Prev()
	}
}

// stepWrites moves the buffered position one write in the iterator's
// direction.
func (i *Iterator) stepWrites() {
	if i.reverse {
		i.writesValid = i.writes.Prev()
	} else {
		i.writesValid = i.writes.Next()
	}
}

// _ is a type assertion
var _ kvtx.BlockIterator = (*Iterator)(nil)
