package mysql

import (
	"bytes"
	"strings"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/s4wave/spacewave/db/kvtx"
)

// keySpan selects the keys under a prefix whose next component lies between
// two inclusive bounds. Each bound is an encoded component: 0 for NULL, or 1
// and an ordered value (see encodeKey). The span may select more keys than its
// range, never fewer. The engine filters the rest because PreciseMatch is
// false.
type keySpan struct {
	// lower is the least component, or nil to start at the prefix.
	lower []byte
	// upper is the greatest component, or nil to walk to the prefix's end.
	upper []byte
}

// nullComponent bounds the NULL and non-NULL keys of a column together with
// valueComponent and afterValues.
var (
	nullComponent  = []byte{0}
	valueComponent = []byte{1}
	afterValues    = []byte{2}
)

// spanOf returns the keys of a column of typ that column selects. typ must be
// one the format orders.
func (f TableFormat) spanOf(ctx *sql.Context, typ sql.Type, column sql.MySQLRangeColumnExpr) keySpan {
	// A lower cut at NULL starts at the prefix, so the span includes NULL.
	var span keySpan
	switch cut := column.LowerBound.(type) {
	case sql.AboveNull:
		span.lower = valueComponent
	case sql.AboveAll:
		span.lower = afterValues
	case sql.Below:
		span.lower = f.boundComponent(ctx, typ, cut.Key, true)
	case sql.Above:
		span.lower = f.boundComponent(ctx, typ, cut.Key, true)
	}

	// An upper cut at AboveAll walks to the prefix's end.
	switch cut := column.UpperBound.(type) {
	case sql.BelowNull, sql.AboveNull:
		span.upper = nullComponent
	case sql.Below:
		span.upper = f.boundComponent(ctx, typ, cut.Key, false)
	case sql.Above:
		span.upper = f.boundComponent(ctx, typ, cut.Key, false)
	}
	return span
}

// boundComponent encodes a range bound as an inclusive component bound that
// holds every key of a value of typ within the range. Converting a number or time
// rounds it to the nearest value of typ, which never passes the least value
// above a lower bound or the greatest value below an upper bound. A bound past
// either end of typ's range selects all or none of its values. GMS wraps a
// negative into an unsigned type, so the converted value is not used there.
// It returns nil, an open bound, when the key does not convert.
func (f TableFormat) boundComponent(ctx *sql.Context, typ sql.Type, key any, lower bool) []byte {
	// Convert the bound as stored values were converted.
	value, inRange, err := keyValue(ctx, typ, key)
	if err != nil {
		return nil
	}

	// Place a bound beyond typ's range at that end of the column's keys.
	switch inRange {
	case sql.Underflow:
		if lower {
			return valueComponent
		}
		return nullComponent
	case sql.Overflow:
		if lower {
			return afterValues
		}
		return nil
	}

	// CHAR keys lack trailing spaces, so text that sorts below a bound's own
	// spaces, such as a tab, has a greater key than the bound. The conversion
	// trimmed them from value, so look at the bound as it came.
	if !lower && types.IsChar(typ) && endsInSpace(ctx, key) {
		return nil
	}

	// Encode the converted value as a stored key component.
	component, _, err := f.encodeKey(ctx, sql.Schema{{Type: typ}}, sql.Row{value}, nil)
	if err != nil {
		return nil
	}
	return component
}

// endsInSpace reports whether bound is text, as a string or bytes and possibly
// in a wrapper, that ends in a space. It also reports true for a wrapper it
// cannot read.
func endsInSpace(ctx *sql.Context, bound any) bool {
	// Read a wrapped bound.
	text, err := sql.UnwrapAny(ctx, bound)
	if err != nil {
		return true
	}

	// Only text can end in a space.
	switch text := text.(type) {
	case string:
		return strings.HasSuffix(text, " ")
	case []byte:
		return bytes.HasSuffix(text, []byte(" "))
	}
	return false
}

// keys returns the keys that are prefix followed by a component within the span.
// Components end where their own bytes say, so every key with a component's
// bytes after prefix holds that component.
func (s keySpan) keys(prefix []byte) keyRange {
	end, _ := kvtx.PrefixSuccessor(append(bytes.Clone(prefix), s.upper...))
	return keyRange{start: append(bytes.Clone(prefix), s.lower...), end: end}
}

// keyRange is the keys from start up to but excluding end.
type keyRange struct {
	// start is the least key, or empty for the first key of the tree.
	start []byte
	// end is the least key above the range, or nil for the end of the tree.
	end []byte
}

// contains reports whether key is in the range.
func (r keyRange) contains(key []byte) bool {
	return bytes.Compare(key, r.start) >= 0 && (r.end == nil || bytes.Compare(key, r.end) < 0)
}

// empty reports whether no key can be in the range.
func (r keyRange) empty() bool {
	return !r.contains(r.start)
}

// seek moves it to the range's first key, or with reverse to its last key. it
// must iterate a whole tree in that direction. When the range holds no key, it
// stands outside the range or on no entry.
func (r keyRange) seek(it kvtx.Iterator, reverse bool) error {
	// A forward walk begins at the least key.
	if !reverse {
		return it.Seek(r.start)
	}

	// A reverse walk begins below end, which the range excludes.
	if err := it.Seek(r.end); err != nil {
		return err
	}
	if r.end != nil && it.Valid() && bytes.Equal(it.Key(), r.end) {
		it.Next()
	}
	return nil
}
