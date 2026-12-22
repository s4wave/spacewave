package mysql

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/pkg/errors"
)

// encodeKey encodes SQL equality keys, one self-delimiting component per column.
// Values are converted to their column type. NULL sorts before every value. A
// number is a fixed-width word in SQL order (see orderedWord). The page format
// also orders text, binary, time and decimal values (see appendOrderedValue).
// Any other value is length framed, which preserves equality but not order. The
// row block format frames text this way, by its collation's weights.
// The second result reports whether any component is NULL. Row and schema must
// have equal lengths. columns is nil or supplies one prefix definition per
// column.
func (f TableFormat) encodeKey(ctx *sql.Context, schema sql.Schema, row sql.Row, columns []*TableIndexColumn) ([]byte, bool, error) {
	// Encode each component independently so NULL and composite keys cannot collide.
	key := make([]byte, 0, len(row)*8)
	hasNull := false
	for ord, col := range schema {
		// Represent NULL separately from every non-null value, including empty text.
		if row[ord] == nil {
			key = append(key, 0)
			hasNull = true
			continue
		}

		// Convert values before encoding so probes and stored rows share an identity.
		value, _, err := keyValue(ctx, col.Type, row[ord])
		if err != nil {
			return nil, false, err
		}

		// Encode a number as its ordered word.
		if word, ok := orderedWord(value); ok {
			key = append(key, 1)
			key = binary.BigEndian.AppendUint64(key, word)
			continue
		}

		// Order the remaining types the page format can.
		length := 0
		if len(columns) != 0 {
			length = int(columns[ord].GetLength())
		}
		if f == TableFormat_TABLE_FORMAT_PAGES && orderedValueType(col.Type) {
			key, err = appendOrderedValue(append(key, 1), col.Type, value, length)
			if err != nil {
				return nil, false, err
			}
			continue
		}

		// Use SQL wire values for other scalar types and collation weights for strings.
		wire, err := col.Type.SQL(ctx, nil, value)
		if err != nil {
			return nil, false, err
		}
		data := wire.Raw()
		if typ, ok := col.Type.(sql.StringType); ok && typ.IsStringType() {
			var weights bytes.Buffer
			if err := typ.Collation().WriteWeightString(&weights, indexedText(typ, string(data), length)); err != nil {
				return nil, false, err
			}
			data = weights.Bytes()
		}

		// Frame the non-null component with its byte length.
		key = append(key, 1)
		key = binary.AppendUvarint(key, uint64(len(data)))
		key = append(key, data...)
	}
	return key, hasNull, nil
}

// indexedText returns the part of text that a key of typ holds. length is the
// index prefix length, or zero for the whole value.
func indexedText(typ sql.StringType, text string, length int) string {
	// Apply index prefix lengths in characters, or bytes for binary columns.
	if length > 0 {
		if types.IsBinaryType(typ) {
			text = text[:min(length, len(text))]
		} else {
			runes := []rune(text)
			text = string(runes[:min(length, len(runes))])
		}
	}

	// CHAR comparison discards trailing spaces before applying the collation.
	if types.IsChar(typ) {
		text = strings.TrimRight(text, " ")
	}
	return text
}

// keyValue converts v to the value of typ that keys encode, with signed zero
// normalized to zero, which SQL compares equal to it.
func keyValue(ctx *sql.Context, typ sql.Type, v any) (any, sql.ConvertInRange, error) {
	// Convert to the column type and unwrap stored wrappers.
	value, inRange, err := typ.Convert(ctx, v)
	if err != nil {
		return nil, inRange, err
	}
	value, err = sql.UnwrapAny(ctx, value)
	if err != nil {
		return nil, inRange, err
	}

	// Normalize signed zero.
	switch v := value.(type) {
	case float32:
		if v == 0 {
			value = float32(0)
		}
	case float64:
		if v == 0 {
			value = float64(0)
		}
	}
	return value, inRange, nil
}

// orderedWord maps a converted number to a word whose unsigned order is the
// number's SQL order: signed integers with the sign bit flipped, and floats with
// the sign bit flipped when positive and every bit flipped when negative. It
// reports false for any other value, such as a DECIMAL.
func orderedWord(value any) (uint64, bool) {
	switch v := value.(type) {
	case int8:
		return signedWord(int64(v)), true
	case int16:
		return signedWord(int64(v)), true
	case int32:
		return signedWord(int64(v)), true
	case int64:
		return signedWord(v), true
	case int:
		return signedWord(int64(v)), true
	case uint8:
		return uint64(v), true
	case uint16:
		return uint64(v), true
	case uint32:
		return uint64(v), true
	case uint64:
		return v, true
	case uint:
		return uint64(v), true
	case float32:
		return floatWord(float64(v)), true
	case float64:
		return floatWord(v), true
	}
	return 0, false
}

// signedWord maps v to a word in v's order.
func signedWord(v int64) uint64 {
	return uint64(v) ^ 1<<63 //nolint:gosec // the flip maps signed order onto unsigned order.
}

// floatWord maps f to a word in f's order.
func floatWord(f float64) uint64 {
	bits := math.Float64bits(f)
	if bits>>63 != 0 {
		return ^bits
	}
	return bits | 1<<63
}

// ordersType reports whether the keys of a column of typ sort in SQL order, so a
// span of its values is a span of keys.
func (f TableFormat) ordersType(typ sql.Type) bool {
	if types.IsInteger(typ) || types.IsFloat(typ) {
		return true
	}
	return f == TableFormat_TABLE_FORMAT_PAGES && orderedValueType(typ)
}

// maxPageRowKey is the longest row key a page table stores. A page holds each
// key whole, and an inner page holds at least two, so this keeps every page well
// under block.MaxBlockSize.
const maxPageRowKey = 2 << 20

// rowKey encodes the primary columns, or all columns for a keyless row prefix.
// It refuses a key too long for a page.
func (t *Table) rowKey(ctx *sql.Context, row sql.Row) ([]byte, error) {
	// Encode the columns that identify the row.
	var key []byte
	var err error
	if len(t.schema.PkOrdinals) == 0 {
		key, _, err = t.root.GetFormat().encodeKey(ctx, t.schema.Schema, row, nil)
	} else {
		key, _, err = t.columnKey(ctx, row, t.schema.PkOrdinals, nil)
	}
	if err != nil {
		return nil, err
	}

	return key, t.root.GetFormat().checkRowKey(key)
}

// checkRowKey refuses a row key too long for a page.
func (f TableFormat) checkRowKey(key []byte) error {
	// Name the fix for a keyless row, whose key holds every column.
	if f == TableFormat_TABLE_FORMAT_PAGES && len(key) > maxPageRowKey {
		return errors.Errorf("a row of %d bytes is too long to identify by its columns: give the table a shorter primary key", len(key))
	}
	return nil
}

// columnKey encodes the selected row columns in index order.
func (t *Table) columnKey(ctx *sql.Context, row sql.Row, ordinals []int, columns []*TableIndexColumn) ([]byte, bool, error) {
	return t.keyColumns(ordinals, columns).encode(ctx, row)
}

// keyColumns encodes the same columns of many rows.
type keyColumns struct {
	// format is the table's format.
	format TableFormat
	// ordinals are the table positions of the columns, in key order.
	ordinals []int
	// schema holds the column at each ordinal.
	schema sql.Schema
	// columns supplies one prefix definition per column, or is nil.
	columns []*TableIndexColumn
	// values is the row's projection, reused for every row.
	values sql.Row
}

// keyColumns resolves the columns at ordinals once. columns is nil or supplies
// one prefix definition per column.
func (t *Table) keyColumns(ordinals []int, columns []*TableIndexColumn) *keyColumns {
	schema := make(sql.Schema, len(ordinals))
	for i, ord := range ordinals {
		schema[i] = t.schema.Schema[ord]
	}
	return &keyColumns{
		format:   t.root.GetFormat(),
		ordinals: ordinals,
		schema:   schema,
		columns:  columns,
		values:   make(sql.Row, len(ordinals)),
	}
}

// encode encodes the columns of row, and reports whether any is NULL.
func (k *keyColumns) encode(ctx *sql.Context, row sql.Row) ([]byte, bool, error) {
	for i, ord := range k.ordinals {
		k.values[i] = row[ord]
	}
	return k.format.encodeKey(ctx, k.schema, k.values, k.columns)
}

// indexKey encodes the entry key of row in index, whose columns k holds. A key
// that does not identify a unique value ends with rowKey. The second result
// reports whether the key does.
func (k *keyColumns) indexKey(ctx *sql.Context, index *TableIndex, row sql.Row, rowKey []byte) ([]byte, bool, error) {
	// Encode the indexed values.
	key, hasNull, err := k.encode(ctx, row)
	if err != nil {
		return nil, false, err
	}

	// Tell equal values apart by row, except where the index refuses them. A
	// unique index accepts any number of NULLs.
	unique := index.GetUnique() && !hasNull
	if !unique {
		key = append(key, rowKey...)
	}
	return key, unique, nil
}

// encodeColumns encodes values for the table columns at ordinals, in order.
func (t *Table) encodeColumns(ctx *sql.Context, ordinals []int, values sql.Row, columns []*TableIndexColumn) ([]byte, bool, error) {
	schema := make(sql.Schema, len(ordinals))
	for i, ord := range ordinals {
		schema[i] = t.schema.Schema[ord]
	}
	return t.root.GetFormat().encodeKey(ctx, schema, values, columns)
}
