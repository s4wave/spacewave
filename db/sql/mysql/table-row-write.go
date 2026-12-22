package mysql

import (
	"encoding/binary"
	"math"

	"github.com/dolthub/go-mysql-server/sql"
)

// maxPlainValue bounds the text and bytes that appendRow writes. A blob stores
// far longer values inline, so each one it writes is inline there too.
const maxPlainValue = 64 << 10

// appendRow appends the encoded TableRow of row to buf, and gives the bytes that
// BuildTableRow and MarshalVT give. It builds no message and no cursor. It
// reports false, and buf is unusable, when a value is not a number, a boolean,
// or text or bytes of at most maxPlainValue.
func appendRow(buf []byte, row sql.Row) ([]byte, bool) {
	for _, value := range row {
		// Leave one byte for the column's length, which most columns fit in.
		buf = append(buf, rowColumnsTag, 0)
		start := len(buf)
		var ok bool
		if buf, ok = appendColumn(buf, value); !ok {
			return buf, false
		}

		// Write the length, moving a longer column to make room for it.
		size := len(buf) - start
		if size < 0x80 {
			buf[start-1] = byte(size) //nolint:gosec // size is under 0x80
			continue
		}
		var length [binary.MaxVarintLen64]byte
		n := binary.PutUvarint(length[:], uint64(size))
		buf = append(buf, length[1:n]...)
		copy(buf[start-1+n:], buf[start:start+size])
		copy(buf[start-1:], length[:n])
	}
	return buf, true
}

// appendColumn appends the encoded TableColumn of value to buf, which is empty
// for NULL. It reports false for a value it does not write.
func appendColumn(buf []byte, value any) ([]byte, bool) {
	switch v := value.(type) {
	case nil:
		return buf, true
	case bool:
		bit := byte(0)
		if v {
			bit = 1
		}
		return append(buf, columnBoolTag, bit), true
	case int:
		return appendInt(buf, int64(v)), true
	case int8:
		return appendInt(buf, int64(v)), true
	case int16:
		return appendInt(buf, int64(v)), true
	case int32:
		return appendInt(buf, int64(v)), true
	case int64:
		return appendInt(buf, v), true
	case uint:
		return appendUint(buf, uint64(v)), true
	case uint8:
		return appendUint(buf, uint64(v)), true
	case uint16:
		return appendUint(buf, uint64(v)), true
	case uint32:
		return appendUint(buf, uint64(v)), true
	case uint64:
		return appendUint(buf, v), true
	case float32:
		return appendFloat(buf, float64(v)), true
	case float64:
		return appendFloat(buf, v), true
	case string:
		return appendInlineBlob(buf, columnStringTag, v)
	case []byte:
		return appendInlineBlob(buf, columnBytesTag, v)
	}
	return buf, false
}

// appendInt appends the field of a signed integer.
func appendInt(buf []byte, v int64) []byte {
	return binary.AppendUvarint(append(buf, columnIntTag), uint64(v)) //nolint:gosec // a varint holds the bits.
}

// appendUint appends the field of an unsigned integer.
func appendUint(buf []byte, v uint64) []byte {
	return binary.AppendUvarint(append(buf, columnUintTag), v)
}

// appendFloat appends the field of a floating-point number.
func appendFloat(buf []byte, v float64) []byte {
	return binary.LittleEndian.AppendUint64(append(buf, columnFloatTag), math.Float64bits(v))
}

// appendInlineBlob appends the field tag holding an encoded Blob of data, all in
// its root. It reports false for data longer than maxPlainValue.
func appendInlineBlob[T string | []byte](buf []byte, tag byte, data T) ([]byte, bool) {
	// An empty blob has no fields.
	if len(data) > maxPlainValue {
		return buf, false
	}
	buf = append(buf, tag)
	if len(data) == 0 {
		return append(buf, 0), true
	}

	// Write the blob's length, its size field and its bytes.
	size := uint64(len(data))
	buf = binary.AppendUvarint(buf, 2+2*uvarintLen(size)+size)
	buf = binary.AppendUvarint(append(buf, blobSizeTag), size)
	buf = binary.AppendUvarint(append(buf, blobDataTag), size)
	return append(buf, data...), true
}

// uvarintLen returns the bytes that v takes as a varint.
func uvarintLen(v uint64) uint64 {
	n := uint64(1)
	for ; v >= 0x80; v >>= 7 {
		n++
	}
	return n
}
