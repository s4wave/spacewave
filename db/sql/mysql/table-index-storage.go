package mysql

import (
	"bytes"
	"encoding/binary"
	"time"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// indexTree opens the secondary index's tree within the table transaction.
func (t *Table) indexTree(ctx *sql.Context, index *TableIndex, write bool) (kvtx.BlockTx, error) {
	cursor, err := t.indexCursor(index)
	if err != nil {
		return nil, err
	}
	return t.openTree(GetDbContext(ctx), index.GetKeyValue(), cursor, write)
}

// indexCursor locates the secondary index's tree in the table's block graph.
func (t *Table) indexCursor(index *TableIndex) (*block.Cursor, error) {
	for i, candidate := range t.root.GetIndexes() {
		if candidate == index {
			return t.bcs.FollowSubBlock(8).FollowSubBlock(uint32(i)).FollowSubBlock(5), nil //nolint:gosec
		}
	}
	return nil, errors.New("index is not attached to table")
}

// secondaryKey encodes index columns, suffixing nonunique and NULL keys by row.
func (t *Table) secondaryKey(ctx *sql.Context, index *TableIndex, row sql.Row, rowKey []byte) ([]byte, bool, error) {
	meta, err := t.metaOf(index)
	if err != nil {
		return nil, false, err
	}
	return meta.entryKey(ctx, row, rowKey)
}

// indexValue returns the value of an index entry for the row at rowKey. The row
// block format stores rowKey itself. The page format stores the length of the
// row key that a duplicate's entry key ends with, or zero and the row key when
// the entry key identifies a unique value alone.
func (f TableFormat) indexValue(rowKey []byte, unique bool) []byte {
	if f != TableFormat_TABLE_FORMAT_PAGES {
		return rowKey
	}
	if !unique {
		return binary.AppendUvarint(nil, uint64(len(rowKey)))
	}
	return append([]byte{0}, rowKey...)
}

// indexedRowKey returns the row key that an index entry names (see indexValue).
// The result shares memory with key or value.
func (f TableFormat) indexedRowKey(key, value []byte) ([]byte, error) {
	// The value is the row key in the row block format.
	if f != TableFormat_TABLE_FORMAT_PAGES {
		return value, nil
	}

	// Read the row key from the value or from the end of the entry key.
	length, n := binary.Uvarint(value)
	if n <= 0 || length > uint64(len(key)) {
		return nil, errors.New("index entry does not name a row")
	}
	if length == 0 {
		return value[n:], nil
	}
	return key[uint64(len(key))-length:], nil
}

// moveIndexEntries replaces the secondary references of a row that changed from
// oldRow at oldKey to newRow at newKey, and leaves each one that stays the same.
func (t *Table) moveIndexEntries(ctx *sql.Context, oldRow sql.Row, oldKey []byte, newRow sql.Row, newKey []byte) error {
	format := t.root.GetFormat()
	sameKey := bytes.Equal(oldKey, newKey)
	for _, index := range t.root.GetIndexes() {
		// Equal values under an equal row key make an equal entry.
		meta, err := t.metaOf(index)
		if err != nil {
			return err
		}
		if sameKey && meta.err == nil && sameValues(oldRow, newRow, meta.key.ordinals) {
			continue
		}

		// Compare the entries before opening the index's tree.
		oldEntry, oldUnique, err := meta.entryKey(ctx, oldRow, oldKey)
		if err != nil {
			return err
		}
		newEntry, newUnique, err := meta.entryKey(ctx, newRow, newKey)
		if err != nil {
			return err
		}
		value := format.indexValue(newKey, newUnique)
		moved := !bytes.Equal(oldEntry, newEntry)
		if !moved && bytes.Equal(value, format.indexValue(oldKey, oldUnique)) {
			continue
		}

		// Move the entry through the enclosing block transaction.
		tree, err := t.indexTree(ctx, index, true)
		if err != nil {
			return err
		}
		if moved {
			err = tree.Delete(GetDbContext(ctx), oldEntry)
		}
		if err == nil {
			err = tree.Set(GetDbContext(ctx), newEntry, value)
		}
		tree.Discard()
		if err != nil {
			return err
		}
	}
	return nil
}

// sameValues reports whether two rows hold the same plain values at ordinals, so
// that both encode to the same key. It reports false for other types of value,
// and for equal values of two types.
func sameValues(a, b sql.Row, ordinals []int) bool {
	for _, ord := range ordinals {
		same := false
		switch v := a[ord].(type) {
		case nil:
			same = b[ord] == nil
		case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, string, types.Timespan:
			same = v == b[ord]
		case []byte:
			w, ok := b[ord].([]byte)
			same = ok && bytes.Equal(v, w)
		case time.Time:
			w, ok := b[ord].(time.Time)
			same = ok && v.Equal(w)
		}
		if !same {
			return false
		}
	}
	return true
}

// writeIndexes adds or removes every secondary reference for a stored row.
func (t *Table) writeIndexes(ctx *sql.Context, row sql.Row, rowKey []byte, remove bool) error {
	for _, index := range t.root.GetIndexes() {
		// Compute the index entry before opening its tree.
		key, unique, err := t.secondaryKey(ctx, index, row, rowKey)
		if err != nil {
			return err
		}
		tree, err := t.indexTree(ctx, index, true)
		if err != nil {
			return err
		}

		// Mutate the tree through the enclosing block transaction.
		if remove {
			err = tree.Delete(GetDbContext(ctx), key)
		} else {
			err = tree.Set(GetDbContext(ctx), key, t.root.GetFormat().indexValue(rowKey, unique))
		}
		tree.Discard()
		if err != nil {
			return err
		}
	}
	return nil
}

// rowAtKey reads one primary tree key and decodes only that row.
func (t *Table) rowAtKey(ctx *sql.Context, key []byte) (sql.Row, error) {
	// Open the partition that stores every row.
	part, err := t.rowPartition()
	if err != nil {
		return nil, err
	}
	tree, err := part.BuildTreeTx(GetDbContext(ctx), false)
	if err != nil {
		return nil, err
	}
	defer tree.Discard()

	// Resolve the single row without opening an iterator.
	return t.treeRow(ctx, tree, key)
}
