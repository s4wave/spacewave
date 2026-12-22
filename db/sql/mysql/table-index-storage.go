package mysql

import (
	"encoding/binary"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

// indexTree opens the secondary index's tree within the table transaction.
func (t *Table) indexTree(ctx *sql.Context, index *TableIndex, write bool) (kvtx.BlockTx, error) {
	for i, candidate := range t.root.GetIndexes() {
		if candidate == index {
			cursor := t.bcs.FollowSubBlock(8).FollowSubBlock(uint32(i)).FollowSubBlock(5) //nolint:gosec
			return t.openTree(GetDbContext(ctx), index.GetKeyValue(), cursor, write)
		}
	}
	return nil, errors.New("index is not attached to table")
}

// secondaryKey encodes index columns, suffixing nonunique and NULL keys by row.
func (t *Table) secondaryKey(ctx *sql.Context, index *TableIndex, row sql.Row, rowKey []byte) ([]byte, bool, error) {
	// Encode indexed values using the table's canonical column representation.
	ordinals, err := t.indexColumnOrdinals(index.GetColumns())
	if err != nil {
		return nil, false, err
	}
	key, hasNull, err := t.columnKey(ctx, row, ordinals, index.GetColumns())
	if err != nil {
		return nil, false, err
	}

	// Keep each duplicate separately while unique non-null values have one key.
	unique := index.GetUnique() && !hasNull
	if !unique {
		key = append(key, rowKey...)
	}
	return key, unique, nil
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
