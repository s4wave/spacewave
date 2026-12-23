package mysql

import (
	"encoding/binary"
	"math"
	"unicode/utf8"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/pkg/errors"
)

// errKeyValue reports a page table key that ends inside a value.
var errKeyValue = errors.New("key ends inside a value")

// readableKeyType reports whether page table keys hold values of typ in a form
// that reads back: integers, floating-point numbers, and text whose collation
// weighs each character by its code. CHAR keys lack trailing spaces.
func readableKeyType(typ sql.Type) bool {
	if _, extended := typ.(sql.ExtendedType); extended {
		return false
	}
	if types.IsInteger(typ) || types.IsFloat(typ) {
		return true
	}
	text, ok := typ.(sql.StringType)
	return ok && types.IsTextOnly(typ) && !types.IsChar(typ) &&
		text.Collation() == sql.Collation_utf8mb4_0900_bin
}

// readKey reads the components that key begins with, which hold the columns at
// ordinals in order, and sets those that projection places in row. Every column
// must have a readableKeyType. It reports false when the key may stand for
// another value than the stored one.
func readKey(schema sql.Schema, projection *rowProjection, row sql.Row, ordinals []int, key []byte) (bool, error) {
	for _, ord := range ordinals {
		value, rest, exact, err := readKeyValue(schema[ord].Type, key)
		if err != nil || !exact {
			return false, err
		}
		if at := projection.position(ord); at >= 0 {
			row[at] = value
		}
		key = rest
	}
	return true, nil
}

// readKeyValue reads the component that key begins with, as the type that a row
// stores for typ, and returns the bytes after it. It reports false for a value
// that encodeKey also gives another value: zero, which stands for negative zero
// too, and text with a replacement character, which stands for invalid bytes too.
func readKeyValue(typ sql.Type, key []byte) (any, []byte, bool, error) {
	// Read NULL.
	if len(key) == 0 {
		return nil, nil, false, errKeyValue
	}
	null, key := key[0] == 0, key[1:]
	if null {
		return nil, key, true, nil
	}

	// Read text.
	if _, ok := typ.(sql.StringType); ok {
		return readOrderedText(key)
	}

	// Read a number's word.
	if len(key) < 8 {
		return nil, nil, false, errKeyValue
	}
	word, key := binary.BigEndian.Uint64(key), key[8:]
	switch {
	case types.IsUnsigned(typ):
		return word, key, true, nil
	case types.IsFloat(typ):
		value := wordFloat(word)
		return value, key, value != 0, nil
	}
	return int64(word ^ 1<<63), key, true, nil //nolint:gosec // the flip undoes signedWord.
}

// wordFloat undoes floatWord.
func wordFloat(word uint64) float64 {
	if word>>63 == 0 {
		return math.Float64frombits(^word)
	}
	return math.Float64frombits(word &^ (1 << 63))
}

// readOrderedText undoes appendOrderedText for a collation that weighs each
// character by its code, and returns the bytes after the text. It reports false
// for text with a replacement character.
func readOrderedText(key []byte) (any, []byte, bool, error) {
	// ASCII takes one byte a character, so the text is seldom longer than this.
	end := 0
	for end < len(key) && key[end] != textEnd && key[end] < 0x80 {
		end++
	}
	text := make([]byte, end)
	for i := range text {
		text[i] = key[i] - 1
	}
	key = key[end:]

	// Read the remaining characters one weight at a time.
	for {
		if len(key) == 0 {
			return nil, nil, false, errKeyValue
		}
		if key[0] == textEnd {
			return string(text), key[1:], true, nil
		}
		weight, size := readWeight(key)
		if size == 0 {
			return nil, nil, false, errKeyValue
		}
		if weight == utf8.RuneError {
			return nil, nil, false, nil
		}
		text = utf8.AppendRune(text, rune(weight)) //nolint:gosec // a weight is a character's code.
		key = key[size:]
	}
}

// readWeight undoes appendWeight and returns the bytes it read, or zero when key
// ends inside the weight.
func readWeight(key []byte) (uint32, int) {
	// The first byte's leading ones count the bytes that follow it.
	first := key[0]
	size := 5
	switch {
	case first < 0x80:
		return uint32(first) - 1, 1
	case first < 0xc0:
		size = 2
	case first < 0xe0:
		size = 3
	case first < 0xf0:
		size = 4
	}
	if len(key) < size {
		return 0, 0
	}

	// The first byte holds the high bits below its leading ones and a zero.
	weight := uint32(0)
	if size < 5 {
		weight = uint32(first) & (1<<(8-size) - 1)
	}
	for _, b := range key[1:size] {
		weight = weight<<8 | uint32(b)
	}
	return weight, size
}
