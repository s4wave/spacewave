package kvtx_prefixer

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/kvtx"
)

// Iterator iterates over the store with a given prefix.
type Iterator struct {
	t  *tx
	it kvtx.Iterator
}

// NewIterator constructs a new iterator.
func NewIterator(ctx context.Context, t *tx, prefix []byte, sort, rev bool) *Iterator {
	it := t.lower.Iterate(ctx, bytes.Join([][]byte{t.prefix, prefix}, nil), sort, rev)
	return &Iterator{t: t, it: it}
}

// Underlying returns the underlying iterator.
func (i *Iterator) Underlying() kvtx.Iterator {
	return i.it
}

// Err returns any error that has closed the iterator.
// May return context.Canceled if closed.
func (i *Iterator) Err() error {
	return i.it.Err()
}

// Valid returns if the iterator points to a valid entry.
//
// If err is set, returns false.
func (i *Iterator) Valid() bool {
	return i.it.Valid()
}

// Key returns the current entry key, or nil if not valid.
func (i *Iterator) Key() []byte {
	k := i.it.Key()
	plen := len(i.t.prefix)
	if len(k) <= plen {
		return nil
	}
	return bytes.Clone(k[plen:])
}

// Value returns the current entry value, or nil if not valid.
//
// May cache the value between calls, copy if modifying.
func (i *Iterator) Value() ([]byte, error) {
	return i.it.Value()
}

// ValueCopy copies the value to the given byte slice and returns it.
// If the slice is not big enough (cap), ValueCopy must create a new slice
// and return it.
// May use the value cached from Value() call as the source of the data.
// May return nil if !Valid().
func (i *Iterator) ValueCopy(bt []byte) ([]byte, error) {
	return i.it.ValueCopy(bt)
}

// Next advances to the next entry and returns Valid.
func (i *Iterator) Next() bool {
	return i.it.Next()
}

// Seek moves the iterator to the first key >= the provided key (or <= in reverse mode).
func (i *Iterator) Seek(k []byte) error {
	if len(k) == 0 {
		// special case: seek to beginning or end
		return i.it.Seek(nil)
	}
	// prepend prefix
	return i.it.Seek(bytes.Join([][]byte{i.t.prefix, k}, nil))
}

// Close closes the iterator.
func (i *Iterator) Close() {
	i.it.Close()
}

// ShowDeleted makes the wrapped iterator stand on deleted keys when it can,
// and reports whether it does.
func (i *Iterator) ShowDeleted() bool {
	return kvtx.ShowDeleted(i.it)
}

// Deleted reports whether the wrapped iterator stands on a deleted key.
func (i *Iterator) Deleted() bool {
	return kvtx.Deleted(i.it)
}

// _ is a type assertion
var _ kvtx.DeletedIterator = (*Iterator)(nil)
