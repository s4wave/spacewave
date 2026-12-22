package mysql

import (
	"encoding/binary"
	"math/big"
	"time"

	"github.com/cockroachdb/apd/v3"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/pkg/errors"
)

// The ordered value encodings below sort as SQL sorts the values, and each ends
// where its own bytes say it does, so the components of a key can follow each
// other without a length in front. Keys are stored: a change to an encoding
// needs a new table format.

const (
	// textEnd ends a text value. No character encodes to it, so a text sorts
	// before every longer text that begins with it.
	textEnd = 0
	// binaryEscape begins the two bytes that stand for a zero byte or the end of
	// a binary value.
	binaryEscape = 0
	// binaryEnd follows binaryEscape at the end of a binary value.
	binaryEnd = 0
	// binaryZero follows binaryEscape for a zero byte. It is above binaryEnd, so
	// a value sorts before every longer value that begins with it.
	binaryZero = 1
	// decimalZero is the first byte of a decimal without digits. A larger first
	// byte counts the bytes of a positive decimal, and a smaller one those of a
	// negative decimal.
	decimalZero = 0x80
	// decimalMaxBytes bounds the magnitude of a decimal so its count fits the
	// first byte. 65 digits, the most SQL allows, take 27 bytes.
	decimalMaxBytes = 0x7f
)

// orderedValueType reports whether appendOrderedValue encodes values of typ.
func orderedValueType(typ sql.Type) bool {
	if text, ok := typ.(sql.StringType); ok && text.IsStringType() {
		return true
	}
	return types.IsTime(typ) || types.IsTimespan(typ) || types.IsDecimal(typ)
}

// appendOrderedValue appends the ordered encoding of a converted text, binary,
// time or decimal value. length is the index prefix length, or zero for the
// whole value.
func appendOrderedValue(key []byte, typ sql.Type, value any, length int) ([]byte, error) {
	switch v := value.(type) {
	case string:
		text, ok := typ.(sql.StringType)
		if !ok {
			return nil, ErrUnexpectedType
		}
		return appendOrderedText(key, text, indexedText(text, v, length))
	case []byte:
		text, ok := typ.(sql.StringType)
		if !ok {
			return nil, ErrUnexpectedType
		}
		return appendOrderedBinary(key, indexedText(text, string(v), length)), nil
	case time.Time:
		return binary.BigEndian.AppendUint64(key, signedWord(v.UnixMicro())), nil
	case types.Timespan:
		return binary.BigEndian.AppendUint64(key, signedWord(int64(v))), nil
	case *apd.Decimal:
		decimal, ok := typ.(sql.DecimalType)
		if !ok {
			return nil, ErrUnexpectedType
		}
		return appendOrderedDecimal(key, v, int32(decimal.Scale()))
	}
	return nil, ErrUnexpectedType
}

// appendOrderedText appends the collation weight of each character and textEnd.
func appendOrderedText(key []byte, typ sql.StringType, text string) ([]byte, error) {
	// The binary collation orders bytes rather than characters.
	collation := typ.Collation()
	if collation == sql.Collation_binary {
		return appendOrderedBinary(key, text), nil
	}

	// Append the weights in order.
	weigh := collation.Sorter()
	for _, char := range text {
		weight := weigh(char)
		if weight < 0 {
			return nil, errors.Errorf("character %U has no sort order in %s", char, collation.Name())
		}
		key = appendWeight(key, uint32(weight))
	}
	return append(key, textEnd), nil
}

// appendWeight appends weight in one to five bytes whose order is the order of
// the weights. The first byte's leading ones count the bytes that follow it, as
// in UTF-8, and a one-byte weight is raised by one to keep textEnd free. ASCII
// text therefore takes one byte a character where the collation orders it by its
// codes.
func appendWeight(key []byte, weight uint32) []byte {
	switch {
	case weight < 0x7f:
		return append(key, byte(weight+1))
	case weight < 1<<14:
		return append(key, 0x80|byte(weight>>8), byte(weight)) //nolint:gosec // the case bounds the high byte.
	case weight < 1<<21:
		return append(key, 0xc0|byte(weight>>16), byte(weight>>8), byte(weight)) //nolint:gosec // the case bounds the high byte.
	case weight < 1<<28:
		return append(key, 0xe0|byte(weight>>24), byte(weight>>16), byte(weight>>8), byte(weight)) //nolint:gosec // the case bounds the high byte.
	default:
		return binary.BigEndian.AppendUint32(append(key, 0xf0), weight)
	}
}

// appendOrderedBinary appends the bytes of data with each zero byte escaped,
// then the end marker.
func appendOrderedBinary(key []byte, data string) []byte {
	for i := range len(data) {
		key = append(key, data[i])
		if data[i] == binaryEscape {
			key = append(key, binaryZero)
		}
	}
	return append(key, binaryEscape, binaryEnd)
}

// appendOrderedDecimal appends v counted in units of 10^-scale: the number of
// bytes in its magnitude, above decimalZero when positive and below it when
// negative, then the magnitude, with its bits flipped when negative.
func appendOrderedDecimal(key []byte, v *apd.Decimal, scale int32) ([]byte, error) {
	// Count the units, which equal decimals share however they were written.
	if v.Form != apd.Finite {
		return nil, errors.Errorf("decimal %s is not a number", v.String())
	}
	units := v.Coeff.MathBigInt()
	if shift := int64(v.Exponent) + int64(scale); shift >= 0 {
		units.Mul(units, new(big.Int).Exp(big.NewInt(10), big.NewInt(shift), nil))
	} else {
		_, rest := units.QuoRem(units, new(big.Int).Exp(big.NewInt(10), big.NewInt(-shift), nil), new(big.Int))
		if rest.Sign() != 0 {
			return nil, errors.Errorf("decimal %s has more than %d decimal places", v.String(), scale)
		}
	}

	// Append the count of magnitude bytes on the side of the sign.
	magnitude := units.Bytes()
	if len(magnitude) > decimalMaxBytes {
		return nil, errors.Errorf("decimal %s is too large for a key", v.String())
	}
	if !v.Negative || len(magnitude) == 0 {
		key = append(key, decimalZero+byte(len(magnitude))) //nolint:gosec // decimalMaxBytes bounds the length.
		return append(key, magnitude...), nil
	}

	// Flip a negative magnitude so a larger one sorts first.
	key = append(key, decimalZero-byte(len(magnitude))) //nolint:gosec // decimalMaxBytes bounds the length.
	for _, b := range magnitude {
		key = append(key, ^b)
	}
	return key, nil
}
