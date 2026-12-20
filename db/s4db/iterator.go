package s4db

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/tidwall/btree"
)

// layer is one sorted source of entries in a merged iterator.
type layer interface {
	// valid reports whether the layer is on an entry.
	valid() bool
	// key returns the current key.
	key() []byte
	// entry returns the current entry.
	entry() ientry
	// seek positions at the first key at or after k, or the last at or
	// before it when reverse. nil selects the first or last key.
	seek(k []byte, reverse bool)
	// step moves to the next key in the direction.
	step(reverse bool)
	// failure returns the first error the layer met, which ended it.
	failure() error
}

// ientry is an entry seen through a merged iterator.
type ientry struct {
	// del marks a deleted key.
	del bool
	// val is a stored value.
	val value
	// data is a buffered value, when buffered is set.
	data []byte
	// buffered selects data over val.
	buffered bool
}

// Iterator merges buffered changes, the memtable, and the runs. The first
// layer holding a key decides its entry. A tombstone hides the key.
type Iterator struct {
	// db reads values.
	db *DB
	// layers holds the sources in priority order: the changes, the
	// memtable, then the runs newest first.
	layers []layer
	// st is the snapshot the memtable and run layers read.
	st *state
	// prefix bounds the keys.
	prefix []byte
	// reverse iterates in descending order.
	reverse bool
	// cache admits foreground external values into blockCache.
	cache bool
	// showDeleted stands on deleted keys instead of stepping over them, as
	// ShowDeleted describes.
	showDeleted bool
	// ctx, unless nil, is the context of the transaction read that opened
	// the iterator, and bound, unless nil, the transaction's bound, as Tx
	// describes: once either ends, Next and Seek fail with its error.
	ctx, bound context.Context
	// started is set once the iterator is positioned.
	started bool
	// ok reports whether the iterator is on an entry.
	ok bool
	// cur is the current key, owned by the iterator.
	cur []byte
	// skip holds a deleted key while settle steps past it.
	skip []byte
	// ent is the current entry.
	ent ientry
	// err is the first error.
	err error
	// reads is the read set of the optimistic transaction iterating, which
	// records the ranges the iterator visits; nil records nothing.
	reads *readSet
	// span is the range the iterator visited since its last Seek, which
	// each step extends to the key it stands on.
	span *keySpan
}

// newIterator returns an unpositioned iterator over st and changes. When cache
// is false (background scans), run layers read data blocks into scratch buffers
// instead of populating the shared block cache.
func newIterator(db *DB, st *state, changes *btree.BTreeG[tentry], prefix []byte, reverse, cache bool) *Iterator {
	// Buffered changes come first.
	it := &Iterator{db: db, st: st, prefix: prefix, reverse: reverse, cache: cache}
	if changes != nil {
		it.layers = append(it.layers, &treeIter[tentry]{
			it:    changes.Iter(),
			keyOf: func(e tentry) []byte { return e.key },
			probe: func(k []byte) tentry { return tentry{key: k} },
			conv:  func(e tentry) ientry { return ientry{del: e.del, data: e.data, buffered: true} },
		})
	}

	// The memtable shadows the runs.
	it.layers = append(it.layers, st.unflushedLayer())
	it.layers = append(it.layers, db.runLayers(st, prefix, cache)...)
	return it
}

// Err returns the first error.
func (it *Iterator) Err() error {
	return it.err
}

// Valid reports whether the iterator is on an entry.
func (it *Iterator) Valid() bool {
	return it.err == nil && it.ok
}

// Key returns the current key.
func (it *Iterator) Key() []byte {
	if !it.Valid() {
		return nil
	}
	return it.cur
}

// ShowDeleted makes the iterator stand on each deleted key it reaches, as an
// entry whose Deleted is set and whose Value is nil, instead of stepping over
// every deleted key before the next live one inside one Seek or Next. A
// caller that bounds its work by time so counts each tombstone as a step.
// Call it before the first Seek or Next. It always takes effect.
func (it *Iterator) ShowDeleted() bool {
	it.showDeleted = true
	return true
}

// Deleted reports whether the iterator stands on a deleted key, which it
// does only after ShowDeleted.
func (it *Iterator) Deleted() bool {
	return it.Valid() && it.ent.del
}

// Value returns the current value, nil on a deleted key.
func (it *Iterator) Value() ([]byte, error) {
	if !it.Valid() || it.ent.del {
		return nil, it.err
	}
	if it.ent.buffered {
		return it.ent.data, nil
	}
	return it.db.readValueWith(it.ent.val, it.cache)
}

// ValueLen returns the current value's length without reading a value chunk.
func (it *Iterator) ValueLen() int {
	switch {
	case !it.Valid(), it.ent.del:
		return 0
	case it.ent.buffered:
		return len(it.ent.data)
	case it.ent.val.isRef():
		return int(it.ent.val.ref.n)
	}
	return len(it.ent.val.inline)
}

// ValueCopy copies the current value into buf.
func (it *Iterator) ValueCopy(buf []byte) ([]byte, error) {
	v, err := it.Value()
	if err != nil || v == nil {
		return nil, err
	}
	return append(buf[:0], v...), nil
}

// ended fails the iterator with its context's error once that context ended,
// and reports whether it did.
func (it *Iterator) ended() bool {
	for _, ctx := range [2]context.Context{it.ctx, it.bound} {
		if ctx != nil && ctx.Err() != nil {
			it.err, it.ok = ctx.Err(), false
			return true
		}
	}
	return false
}

// Next advances to the next entry, or positions at the first when the
// iterator has not started.
func (it *Iterator) Next() bool {
	// Position at the start the first time.
	if it.err != nil || it.ended() {
		return false
	}
	if !it.started {
		return it.Seek(nil) == nil && it.ok
	}

	// Move every layer past the current key and settle on the next.
	if !it.ok {
		return false
	}
	it.stepPast(it.cur)
	ok := it.settle()
	if it.span != nil {
		it.coverReached()
	}
	return ok
}

// Seek positions the iterator at the first key at or after k, or at or
// before it in reverse. nil seeks to the start or the end of the prefix.
func (it *Iterator) Seek(k []byte) error {
	// Clip the seek to the prefix.
	if it.err != nil || it.ended() {
		return it.err
	}
	it.started = true
	from := k
	target := k
	switch end := prefixEnd(it.prefix); {
	case !it.reverse && (k == nil || bytes.Compare(k, it.prefix) < 0):
		target = it.prefix
	case it.reverse && (k == nil || (end != nil && bytes.Compare(k, end) >= 0)):
		target = end
	}

	// Position every layer.
	for _, l := range it.layers {
		l.seek(target, it.reverse)
	}

	// A reverse seek to the prefix's end may land on the end key itself,
	// which lies outside the prefix. Step past the end key, then settle.
	if it.reverse && target != nil {
		for _, l := range it.layers {
			for l.valid() && bytes.Compare(l.key(), target) >= 0 && !bytes.HasPrefix(l.key(), it.prefix) {
				l.step(true)
			}
		}
	}
	it.settle()
	if it.reads != nil {
		it.span = it.reads.addSpan()
		it.coverFrom(from, target)
		it.coverReached()
	}
	return it.err
}

// coverFrom starts the iterator's span where a Seek to k began reading:
// target, the clipped seek key, going forward, or k itself going back, or
// the prefix's end for a nil k.
func (it *Iterator) coverFrom(k, target []byte) {
	if !it.reverse {
		it.span.lo = bytes.Clone(target)
		return
	}
	end := prefixEnd(it.prefix)
	it.span.hi = end
	if k != nil && (end == nil || bytes.Compare(k, end) < 0) {
		it.span.hi = append(bytes.Clone(k), 0)
	}
}

// coverReached extends the iterator's span through the key it stands on, or
// to the prefix's bound in its direction when it ran off the prefix or
// failed: settle read every key between, deleted or not.
func (it *Iterator) coverReached() {
	s := it.span
	switch {
	case it.ok && !it.reverse:
		s.buf = append(s.buf[:0], it.cur...)
		s.buf = append(s.buf, 0)
		s.hi = s.buf
	case it.ok:
		s.buf = append(s.buf[:0], it.cur...)
		s.lo = s.buf
	case !it.reverse:
		s.hi = prefixEnd(it.prefix)
	default:
		s.lo = bytes.Clone(it.prefix)
	}
}

// prefixEnd returns the smallest key above every key with prefix p, or nil
// when none exists.
func prefixEnd(p []byte) []byte {
	end := bytes.Clone(p)
	for i := len(end) - 1; i >= 0; i-- {
		if end[i] != 0xff {
			end[i]++
			return end[:i+1]
		}
	}
	return nil
}

// stepPast moves every layer standing on key past it.
func (it *Iterator) stepPast(key []byte) {
	for _, l := range it.layers {
		if l.valid() && bytes.Equal(l.key(), key) {
			l.step(it.reverse)
		}
	}
}

// settle finds the next key in the direction: the smallest (or largest)
// key any layer stands on, decided by the first layer holding it, skipping
// deletions unless showDeleted is set and stopping at the prefix's end.
func (it *Iterator) settle() bool {
	var skipped uint32
	for {
		// Find the frontier key and the layer that decides it.
		it.ok = false
		var best []byte
		var ent ientry
		for _, l := range it.layers {
			if err := l.failure(); err != nil {
				it.err = err
				return false
			}
			if !l.valid() {
				continue
			}
			k := l.key()
			c := 1
			if best != nil {
				c = bytes.Compare(k, best)
				if it.reverse {
					c = -c
				}
			}
			if best == nil || c < 0 {
				best, ent = k, l.entry()
			}
		}
		if best == nil || !bytes.HasPrefix(best, it.prefix) {
			return false
		}

		// Skip a deleted key, checking context cancellation periodically so
		// scans over dense tombstone ranges stop promptly on shutdown.
		if ent.del && !it.showDeleted {
			if skipped++; skipped&0xff == 0 && it.ended() {
				return false
			}
			it.skip = append(it.skip[:0], best...)
			it.stepPast(it.skip)
			continue
		}
		it.cur, it.ent, it.ok = bytes.Clone(best), ent, true
		return true
	}
}

// Close releases the iterator.
func (it *Iterator) Close() {
	it.layers = nil
	it.ok = false
}

// _ is a type assertion
var _ kvtx.DeletedIterator = (*Iterator)(nil)
