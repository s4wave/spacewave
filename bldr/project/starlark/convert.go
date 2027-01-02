//go:build !js

package bldr_project_starlark

import (
	"math"
	"strconv"

	"github.com/pkg/errors"
	"go.starlark.net/starlark"
)

// maxJSONDepth bounds nested lists, tuples, and dicts when encoding Starlark
// values to JSON so cyclic values fail cleanly instead of overflowing the stack.
const maxJSONDepth = 64

// valueToJSON converts a Starlark value to JSON bytes.
// Supports: string, int, float, bool, None, list, tuple, dict.
func valueToJSON(val starlark.Value) ([]byte, error) {
	// Append the JSON representation of the value.
	var buf []byte
	var err error
	buf, err = appendJSON(buf, val, 0)
	if err != nil {
		return nil, err
	}
	return buf, nil
}

// appendJSON appends the JSON representation of a Starlark value to buf.
func appendJSON(buf []byte, val starlark.Value, depth int) ([]byte, error) {
	if depth > maxJSONDepth {
		return nil, errors.New("value exceeds maximum JSON nesting depth")
	}
	switch v := val.(type) {
	case starlark.NoneType:
		return append(buf, "null"...), nil
	case starlark.Bool:
		if v {
			return append(buf, "true"...), nil
		}
		return append(buf, "false"...), nil
	case starlark.Int:
		i, ok := v.Int64()
		if ok {
			return strconv.AppendInt(buf, i, 10), nil
		}
		u, ok := v.Uint64()
		if ok {
			return strconv.AppendUint(buf, u, 10), nil
		}
		return nil, errors.New("integer value out of range")
	case starlark.Float:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, errors.New("cannot convert non-finite float to JSON")
		}
		return strconv.AppendFloat(buf, f, 'g', -1, 64), nil
	case starlark.String:
		return appendJSONString(buf, string(v)), nil
	case *starlark.List:
		buf = append(buf, '[')
		for i := range v.Len() {
			if i > 0 {
				buf = append(buf, ',')
			}
			var err error
			buf, err = appendJSON(buf, v.Index(i), depth+1)
			if err != nil {
				return nil, err
			}
		}
		return append(buf, ']'), nil
	case starlark.Tuple:
		buf = append(buf, '[')
		for i, item := range v {
			if i > 0 {
				buf = append(buf, ',')
			}
			var err error
			buf, err = appendJSON(buf, item, depth+1)
			if err != nil {
				return nil, err
			}
		}
		return append(buf, ']'), nil
	case *starlark.Dict:
		buf = append(buf, '{')
		items := v.Items()
		for i, item := range items {
			if i > 0 {
				buf = append(buf, ',')
			}
			key, ok := item[0].(starlark.String)
			if !ok {
				return nil, errors.Errorf("dict key must be a string, got %s", item[0].Type())
			}
			buf = appendJSONString(buf, string(key))
			buf = append(buf, ':')
			var err error
			buf, err = appendJSON(buf, item[1], depth+1)
			if err != nil {
				return nil, err
			}
		}
		return append(buf, '}'), nil
	default:
		return nil, errors.Errorf("cannot convert %s to JSON", val.Type())
	}
}

// appendJSONString appends a JSON-encoded string to buf.
func appendJSONString(buf []byte, s string) []byte {
	// Escape each byte of the string for JSON.
	buf = append(buf, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			buf = append(buf, '\\', c)
		case c == '\n':
			buf = append(buf, '\\', 'n')
		case c == '\r':
			buf = append(buf, '\\', 'r')
		case c == '\t':
			buf = append(buf, '\\', 't')
		case c < 0x20:
			buf = append(buf, '\\', 'u', '0', '0', hexDigit(c>>4), hexDigit(c&0xf))
		default:
			buf = append(buf, c)
		}
	}
	return append(buf, '"')
}

// hexDigit encodes a 4-bit value as a lowercase hex digit.
func hexDigit(b byte) byte {
	if b < 10 {
		return '0' + b
	}
	return 'a' + b - 10
}
