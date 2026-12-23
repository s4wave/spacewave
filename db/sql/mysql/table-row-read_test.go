package mysql

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	"github.com/dolthub/vitess/go/sqltypes"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestReadRowMatchesMessage writes and reads random rows directly and
// through their message, and expects the same bytes and values. It cuts and changes the bytes too,
// where the direct read may only decline or agree.
func TestReadRowMatchesMessage(t *testing.T) {
	values := []any{
		nil, true, false, int64(0), int64(-1), int64(math.MaxInt64), int64(math.MinInt64),
		uint64(0), uint64(math.MaxUint64), 0.0, math.Copysign(0, -1), 1.5, math.Inf(-1),
		"", "a", "naïve 日本", strings.Repeat("x", 100), strings.Repeat("x", 121),
		strings.Repeat("x", 900), strings.Repeat("y", maxPlainValue), int8(-3), uint16(9), float32(0.1), []byte{}, []byte{0, 255},
	}
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // The test needs repeatable rows.
	_, cursor := block.NewTransaction(block_mock.NewMockStore(0), nil, nil, nil)
	direct := 0
	for range 2000 {
		// Encode a row.
		row := make(sql.Row, 1+random.IntN(8))
		for i := range row {
			row[i] = values[random.IntN(len(values))]
		}
		stored, err := BuildTableRow(t.Context(), cursor.Detach(false), row, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, err := stored.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}

		// Write the same bytes without the message.
		if direct, ok := appendRow([]byte("before"), row); !ok || !bytes.Equal(direct, append([]byte("before"), data...)) {
			t.Fatalf("wrote %x for %#v, want %x", direct, row, data)
		}

		// Read every column and some of them.
		some := []int{random.IntN(len(row)), random.IntN(len(row))}
		for _, only := range []*rowProjection{nil, newRowProjection(some, 1, len(row)), newRowProjection(nil, 0, len(row))} {
			want, err := stored.fetchSqlColumns(t.Context(), nil, only)
			if err != nil {
				t.Fatal(err)
			}
			if got := readRow(data, len(row), only); got == nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("read %#v at %v, want %#v", got, only, want)
			}
			for i, value := range want {
				if value != nil && !reflect.DeepEqual(value, want[only.position(only.ordinal(i))]) {
					t.Fatalf("placed %#v at %v", want, only)
				}
			}
		}
		if readRow(data, len(row)+1, nil) != nil || readRow(data, len(row)-1, nil) != nil {
			t.Fatal("read a row of another width")
		}

		// Damage the bytes.
		if len(data) == 0 {
			continue
		}
		damaged := append([]byte(nil), data[:1+random.IntN(len(data))]...)
		damaged[random.IntN(len(damaged))] ^= byte(1 << random.IntN(8))
		got := readRow(damaged, len(row), nil)
		if got == nil {
			continue
		}
		direct++
		other := &TableRow{}
		if err := other.UnmarshalVT(damaged); err != nil {
			t.Fatalf("read bytes the message refuses: %v", err)
		}
		if want, err := other.FetchSqlRow(t.Context(), nil); err != nil || fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", want) {
			t.Fatalf("read %#v from damaged bytes, want %#v: %v", got, want, err)
		}
	}
	if direct == 0 {
		t.Fatal("no damaged row was read directly")
	}
}

// TestCheckValueMatchesColumn compares the short checks with the column's own.
func TestCheckValueMatchesColumn(t *testing.T) {
	ctx := sql.NewEmptyContext()
	columnTypes := []sql.Type{
		types.Int8, types.Int16, types.Int24, types.Int32, types.Int64, types.Uint8, types.Uint16, types.Uint24, types.Uint32, types.Uint64,
		types.Boolean, types.Year, types.Float32, types.Float64, types.DatetimeMaxPrecision, types.Date, types.TimestampMaxPrecision, types.Time, types.LongText, types.TinyText, types.LongBlob,
		types.MustCreateStringWithDefaults(sqltypes.VarChar, 3), types.MustCreateStringWithDefaults(sqltypes.Char, 3),
		types.MustCreateString(sqltypes.VarChar, 3, sql.Collation_latin1_bin),
	}
	values := []any{
		nil, int64(1), int64(-1), int64(1 << 40), uint64(1), uint64(math.MaxUint64), 1.5, "", "abc", "abcd", "日本語", "日本語x",
		int64(127), int64(128), int64(-129), int64(255), int64(256), int64(1 << 23), uint64(1 << 24), int8(-1), int16(300), int32(-40000),
		uint8(200), uint16(40000), uint32(1 << 31), time.Unix(0, 0).UTC(), time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC),
		time.Date(-5, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(20000, 1, 1, 0, 0, 0, 0, time.UTC), false,
		"a\xffb", strings.Repeat("x", 255), strings.Repeat("x", 256), []byte("abc"), true,
	}
	for _, typ := range columnTypes {
		for _, nullable := range []bool{false, true} {
			column := &sql.Column{Name: "c", Type: typ, Nullable: nullable}
			for _, value := range values {
				if got, want := checkValue(ctx, column, value), column.Check(ctx, value); got != want {
					t.Errorf("%v accepts %q (%T): %v, want %v", typ, value, value, got, want)
				}
			}
		}
	}
}
