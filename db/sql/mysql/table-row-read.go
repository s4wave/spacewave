package mysql

import (
	"math"
	"slices"
	"time"
	"unicode/utf8"

	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/dolthub/vitess/go/sqltypes"
	"github.com/s4wave/spacewave/db/block/blob"
)

// Wire tags of the fields that readRow reads: the field number and the wire type,
// which is zero for a varint.
const (
	rowColumnsTag   = 1<<3 | 2
	columnBoolTag   = 2 << 3
	columnIntTag    = 3 << 3
	columnUintTag   = 4 << 3
	columnFloatTag  = 5<<3 | 1
	columnStringTag = 6<<3 | 2
	columnBytesTag  = 7<<3 | 2
	blobTypeTag     = 1 << 3
	blobSizeTag     = 2 << 3
	blobDataTag     = 3<<3 | 2
)

// readRow reads the columns that projection places from an encoded TableRow of
// width columns into a row. It builds no message, and gives the values that
// TableRow.FetchSqlRow gives. It returns a nil row when the caller must decode
// the message: for another number of columns than width, for a wanted value that is not a number, a boolean, or text or
// bytes held inline, and for bytes that are not a TableRow.
func readRow(data []byte, width int, projection *rowProjection) sql.Row {
	// Read the columns in order.
	row := projection.newRow(width)
	column := 0
	for idx := 0; idx < len(data); column++ {
		// Find the next column.
		if data[idx] != rowColumnsTag || column == width {
			return nil
		}
		start, end, err := protobuf_go_lite.DecodeLengthDelimited(data, idx+1)
		if err != nil {
			return nil
		}
		idx = end

		// Read its value when the caller wants it.
		at := projection.position(column)
		if at < 0 {
			continue
		}
		value, ok := readColumn(data[start:end])
		if !ok {
			return nil
		}
		row[at] = value
	}

	// Require every column.
	if column != width {
		return nil
	}
	projection.repeat(row)
	return row
}

// readColumn reads an encoded TableColumn as TableColumn.FetchSqlColumn does. It
// reports false for a value it does not read, and for more than one field.
func readColumn(data []byte) (any, bool) {
	// An empty column is NULL.
	if len(data) == 0 {
		return nil, true
	}

	// Read the only field.
	switch data[0] {
	case columnBoolTag:
		value, end, err := protobuf_go_lite.DecodeVarintBool(data, 1)
		return value, err == nil && end == len(data)
	case columnIntTag:
		value, end, err := protobuf_go_lite.DecodeVarintInt64(data, 1)
		return value, err == nil && end == len(data)
	case columnUintTag:
		value, end, err := protobuf_go_lite.DecodeVarint(data, 1)
		return value, err == nil && end == len(data)
	case columnFloatTag:
		value, end, err := protobuf_go_lite.DecodeFloat64(data, 1)
		return value, err == nil && end == len(data)
	case columnStringTag, columnBytesTag:
		start, end, err := protobuf_go_lite.DecodeLengthDelimited(data, 1)
		if err != nil || end != len(data) {
			return nil, false
		}
		inline, ok := readInlineBlob(data[start:])
		if !ok {
			return nil, false
		}
		if data[0] == columnStringTag {
			return string(inline), true
		}
		return slices.Clone(inline), true
	}
	return nil, false
}

// readInlineBlob returns the bytes of an encoded Blob whose root holds them all,
// as Blob.InlineData does. The slice aliases data.
func readInlineBlob(data []byte) ([]byte, bool) {
	// Read the type, the size and the bytes.
	var kind, total uint64
	var inline []byte
	for idx := 0; idx < len(data); {
		var err error
		tag := data[idx]
		switch tag {
		case blobTypeTag:
			kind, idx, err = protobuf_go_lite.DecodeVarint(data, idx+1)
		case blobSizeTag:
			total, idx, err = protobuf_go_lite.DecodeVarint(data, idx+1)
		case blobDataTag:
			var start int
			if start, idx, err = protobuf_go_lite.DecodeLengthDelimited(data, idx+1); err == nil {
				inline = data[start:idx]
			}
		default:
			return nil, false
		}
		if err != nil {
			return nil, false
		}
	}

	// Require all of them.
	if total == 0 {
		return nil, true
	}
	return inline, kind == uint64(blob.BlobType_BlobType_RAW) && uint64(len(inline)) == total
}

// checkValue reports whether column accepts value, as column.Check does. It
// answers at once for the values that most columns hold, and converts others.
func checkValue(ctx *sql.Context, column *sql.Column, value any) bool {
	switch v := value.(type) {
	case nil:
		return column.Nullable
	case int64:
		if signedFits(column.Type, v) {
			return true
		}
	case uint64:
		if unsignedFits(column.Type, v) {
			return true
		}
	case int8:
		if signedFits(column.Type, int64(v)) {
			return true
		}
	case int16:
		if signedFits(column.Type, int64(v)) {
			return true
		}
	case int32:
		if signedFits(column.Type, int64(v)) {
			return true
		}
	case uint8:
		if unsignedFits(column.Type, uint64(v)) {
			return true
		}
	case uint16:
		if unsignedFits(column.Type, uint64(v)) {
			return true
		}
	case uint32:
		if unsignedFits(column.Type, uint64(v)) {
			return true
		}
	case bool:
		// BOOLEAN is a TINYINT, which holds either value.
		if signedFits(column.Type, 1) {
			return true
		}
	case time.Time:
		// Dates out of range convert with a warning, which Check accepts.
		if types.IsTime(column.Type) {
			return true
		}
	case float64:
		if column.Type == types.Float64 {
			return true
		}
	case string:
		// Text within its limit in bytes is within it in characters too.
		text, ok := column.Type.(types.StringType)
		if !ok || !types.IsTextOnly(text) || !utf8.ValidString(v) {
			break
		}
		limit := text.MaxCharacterLength()
		if types.IsTextBlob(text) {
			limit = text.MaxByteLength()
		}
		if int64(len(v)) <= limit {
			return true
		}
	}
	return column.Check(ctx, value)
}

// signedFits reports whether typ is an integer type whose range holds value.
func signedFits(typ sql.Type, value int64) bool {
	least, greatest, ok := integerRange(typ)
	return ok && value >= least && (value < 0 || uint64(value) <= greatest) //nolint:gosec // value is not negative.
}

// unsignedFits reports whether typ is an integer type whose range holds value.
func unsignedFits(typ sql.Type, value uint64) bool {
	_, greatest, ok := integerRange(typ)
	return ok && value <= greatest
}

// integerRange returns the least and greatest values of an integer type, or
// false for any other type.
func integerRange(typ sql.Type) (int64, uint64, bool) {
	// Leave years, bits and decimals to their own conversions.
	number, ok := typ.(types.NumberTypeImpl_)
	if !ok {
		return 0, 0, false
	}

	// Look up the bounds of the storage size.
	switch number.Type() {
	case sqltypes.Int8:
		return math.MinInt8, math.MaxInt8, true
	case sqltypes.Int16:
		return math.MinInt16, math.MaxInt16, true
	case sqltypes.Int24:
		return -1 << 23, 1<<23 - 1, true
	case sqltypes.Int32:
		return math.MinInt32, math.MaxInt32, true
	case sqltypes.Int64:
		return math.MinInt64, math.MaxInt64, true
	case sqltypes.Uint8:
		return 0, math.MaxUint8, true
	case sqltypes.Uint16:
		return 0, math.MaxUint16, true
	case sqltypes.Uint24:
		return 0, 1<<24 - 1, true
	case sqltypes.Uint32:
		return 0, math.MaxUint32, true
	case sqltypes.Uint64:
		return 0, math.MaxUint64, true
	}
	return 0, 0, false
}
