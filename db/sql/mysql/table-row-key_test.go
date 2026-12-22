package mysql

import (
	"bytes"
	"cmp"
	"math"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/dolthub/vitess/go/sqltypes"
)

// TestTableKeyEquality verifies canonical conversions, collation and tuple framing.
func TestTableKeyEquality(t *testing.T) { inTableFormats(t, testTableKeyEquality) }

// testTableKeyEquality runs TestTableKeyEquality for one format.
func testTableKeyEquality(t *testing.T, format TableFormat) {
	// Compare encoded equality with the SQL column comparison contract.
	ctx := sql.NewContext(t.Context())
	text := types.MustCreateString(types.Text.Type(), 64, sql.Collation_utf8mb4_general_ci)
	price, err := types.CreateColumnDecimalType(10, 2)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		// name identifies the equality contract.
		name string
		// schema defines the compared columns.
		schema sql.Schema
		// left is the stored row.
		left sql.Row
		// right is a lookup tuple.
		right sql.Row
		// equal indicates whether the tuples compare equal.
		equal bool
	}{
		{"integer conversion", sql.Schema{{Type: types.Int64}}, sql.Row{int64(10)}, sql.Row{int32(10)}, true},
		{"collation", sql.Schema{{Type: text}}, sql.Row{"Hello"}, sql.Row{"hello"}, true},
		{"tuple framing", sql.Schema{{Type: types.Text}, {Type: types.Text}}, sql.Row{"a", "bc"}, sql.Row{"ab", "c"}, false},
		{"null and empty", sql.Schema{{Type: types.Text}}, sql.Row{nil}, sql.Row{""}, false},
		{"zero byte", sql.Schema{{Type: types.Blob}, {Type: types.Blob}}, sql.Row{[]byte{0}, []byte{}}, sql.Row{[]byte{}, []byte{0}}, false},
		{"decimal places", sql.Schema{{Type: price}}, sql.Row{"1.50"}, sql.Row{"1.5"}, true},
		{"signed zero", sql.Schema{{Type: types.Float64}}, sql.Row{float64(0)}, sql.Row{math.Copysign(0, -1)}, true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// Compare canonical tuples rather than the source Go representations.
			left, _, err := format.encodeKey(ctx, test.schema, test.left, nil)
			if err != nil {
				t.Fatal(err)
			}
			right, _, err := format.encodeKey(ctx, test.schema, test.right, nil)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(left, right) != test.equal {
				t.Fatalf("encoded equality = %v, want %v", bytes.Equal(left, right), test.equal)
			}
		})
	}
}

// TestNumberKeyOrder verifies that number keys sort as SQL sorts their values.
func TestNumberKeyOrder(t *testing.T) { inTableFormats(t, testNumberKeyOrder) }

// testNumberKeyOrder runs TestNumberKeyOrder for one format.
func testNumberKeyOrder(t *testing.T, format TableFormat) {
	ctx := sql.NewContext(t.Context())
	for _, test := range []struct {
		// typ is the column type.
		typ sql.Type
		// values are in ascending SQL order.
		values []any
	}{
		{types.Int64, []any{nil, int64(math.MinInt64), int64(-1), int64(0), int64(1), int64(math.MaxInt64)}},
		{types.Int8, []any{nil, int8(-128), int8(-1), int8(0), int8(127)}},
		{types.Uint64, []any{nil, uint64(0), uint64(1), uint64(1 << 63), uint64(math.MaxUint64)}},
		{types.Float64, []any{nil, math.Inf(-1), -1e300, -1.5, -math.SmallestNonzeroFloat64, float64(0), math.SmallestNonzeroFloat64, 1.5, math.Inf(1)}},
		{types.Float32, []any{nil, float32(-3.5), float32(-1), float32(0), float32(2)}},
	} {
		t.Run(test.typ.String(), func(t *testing.T) {
			// Each key sorts after the key of the value before it.
			schema := sql.Schema{{Type: test.typ}}
			var prev []byte
			for i, value := range test.values {
				key, _, err := format.encodeKey(ctx, schema, sql.Row{value}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if i != 0 && bytes.Compare(prev, key) >= 0 {
					t.Fatalf("key of %v sorts before or at key of %v", value, test.values[i-1])
				}
				prev = key
			}
		})
	}
}

// randomText returns up to six characters that weigh differently by collation,
// from few enough that equal texts and shared prefixes are common.
func randomText(rng *rand.Rand) string {
	chars := []rune{0, 1, ' ', '0', 'A', 'a', 'b', '~', 0x7f, 0x80, 'é', 'ß', 0x7ff, 0x3042, 0xffff, 0x1f600, 0x10ffff}
	text := make([]rune, rng.IntN(6))
	for i := range text {
		text[i] = chars[rng.IntN(len(chars))]
	}
	return string(text)
}

// TestPageKeyOrder verifies that the page format's keys sort as SQL compares
// their values, alone and in front of another column.
func TestPageKeyOrder(t *testing.T) {
	// Each type draws values that are often equal or close.
	text := func(rng *rand.Rand) any { return randomText(rng) }
	bytesOf := func(rng *rand.Rand) any {
		data := make([]byte, rng.IntN(5))
		for i := range data {
			data[i] = []byte{0, 1, 0x7f, 0xff}[rng.IntN(4)]
		}
		return data
	}
	timeOf := func(rng *rand.Rand) any {
		return time.Date(1000+rng.IntN(3)*4000, 1, 1, 0, 0, rng.IntN(3), rng.IntN(3)*400_000_000, time.UTC)
	}
	decimalOf := func(rng *rand.Rand) any {
		return strconv.Itoa(rng.IntN(5)-2) + []string{"", "00", "0000000000000000"}[rng.IntN(3)] + []string{"", ".5", ".50", ".07"}[rng.IntN(4)]
	}
	for _, test := range []struct {
		// name identifies the column type.
		name string
		// typ is the column type.
		typ sql.Type
		// value draws a value of the column.
		value func(rng *rand.Rand) any
	}{
		{"varchar", types.MustCreateString(types.Text.Type(), 64, sql.Collation_Default), text},
		{"general_ci", types.MustCreateString(types.Text.Type(), 64, sql.Collation_utf8mb4_general_ci), text},
		{"0900_ai_ci", types.MustCreateString(types.Text.Type(), 64, sql.Collation_utf8mb4_0900_ai_ci), text},
		{"char", types.MustCreateStringWithDefaults(sqltypes.Char, 10), text},
		{"blob", types.Blob, bytesOf},
		{"datetime", types.Datetime, timeOf},
		{"datetime(6)", types.DatetimeMaxPrecision, timeOf},
		{"date", types.Date, timeOf},
		{"time", types.Time, func(rng *rand.Rand) any { return types.Timespan(rng.IntN(5) - 2) }},
		{"decimal", types.MustCreateDecimalType(30, 2), decimalOf},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Compare random pairs of two-column rows.
			ctx := sql.NewContext(t.Context())
			rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed seed repeats the same values.
			schema := sql.Schema{{Type: test.typ}, {Type: types.Int64}}
			for range 20_000 {
				// Encode both rows.
				rows := [2]sql.Row{}
				keys := [2][]byte{}
				for i := range rows {
					rows[i] = sql.Row{test.value(rng), int64(rng.IntN(3) - 1)}
					if rng.IntN(10) == 0 {
						rows[i][0] = nil
					}
					key, _, err := TableFormat_TABLE_FORMAT_PAGES.encodeKey(ctx, schema, rows[i], nil)
					if err != nil {
						t.Fatalf("%q: %v", rows[i], err)
					}
					keys[i] = key
				}

				// The first column decides, then the second. NULL sorts first.
				want := 0
				switch {
				case rows[0][0] == nil && rows[1][0] == nil:
				case rows[0][0] == nil:
					want = -1
				case rows[1][0] == nil:
					want = 1
				default:
					var err error
					if want, err = test.typ.Compare(ctx, rows[0][0], rows[1][0]); err != nil {
						t.Fatal(err)
					}
				}
				if want == 0 {
					want = cmp.Compare(rows[0][1].(int64), rows[1][1].(int64))
				}
				if got := bytes.Compare(keys[0], keys[1]); got != want {
					t.Fatalf("keys of %q and %q compare as %d, want %d", rows[0], rows[1], got, want)
				}
			}
		})
	}
}

// TestCollationWeights verifies that every collation gives characters weights
// that keys can hold.
func TestCollationWeights(t *testing.T) {
	collations := sql.NewCollationsIterator()
	for collation, ok := collations.Next(); ok; collation, ok = collations.Next() {
		if collation.Sorter == nil {
			continue
		}
		for char := rune(0); char <= 0x10ffff; char += 1 + char/512 {
			if weight := collation.Sorter(char); weight < 0 {
				t.Fatalf("%s gives %U the weight %d", collation.Name, char, weight)
			}
		}
	}
}
