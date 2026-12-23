package mysql

import (
	"context"
	"io"
	"slices"
	"testing"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
)

// TestCharRangeKeepsLowText reads a range that ends in a space through an index
// on a CHAR column, whose keys lack trailing spaces.
func TestCharRangeKeepsLowText(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		ctx, engine, _ := openEditorTestTable(t, format, "a",
			"CREATE TABLE a (id INT PRIMARY KEY, c CHAR(4), KEY (c))",
			"CREATE TABLE b (id INT PRIMARY KEY, c CHAR(4))",
			"INSERT INTO a VALUES (1, 'a\\t'), (2, 'a'), (3, 'b')", "INSERT INTO b SELECT * FROM a")
		for _, where := range []string{"c <= 'a '", "c < 'a '", "c BETWEEN 'a ' AND 'a  '", "c >= 'a '"} {
			indexed := queryRowStrings(t, ctx, engine, "SELECT id FROM a WHERE "+where)
			scanned := queryRowStrings(t, ctx, engine, "SELECT id FROM b WHERE "+where)
			if !slices.Equal(indexed, scanned) {
				t.Errorf("%s reads %v through the index, want %v", where, indexed, scanned)
			}
		}
	})
}

// wrappedText is text that the engine unwraps when it needs the value.
type wrappedText string

// UnwrapAny returns the text.
func (w wrappedText) UnwrapAny(context.Context) (any, error) { return string(w), nil }

// Unwrap returns the text.
func (w wrappedText) Unwrap(context.Context) (string, error) { return string(w), nil }

// IsExactLength reports that MaxByteLength is the text's length.
func (w wrappedText) IsExactLength() bool { return true }

// MaxByteLength returns the text's length.
func (w wrappedText) MaxByteLength() int64 { return int64(len(w)) }

// Compare leaves the comparison to the unwrapped text.
func (w wrappedText) Compare(context.Context, any) (int, bool, error) { return 0, false, nil }

// Hash returns the text.
func (w wrappedText) Hash() any { return string(w) }

// ValueKind returns the kind of the text.
func (w wrappedText) ValueKind() (kind sql.ValueKind) { return kind }

// lookupIDs returns the first column of the rows that a lookup of one range in
// the named index gives, before the engine filters them.
func lookupIDs(t *testing.T, ctx *sql.Context, table *Table, name string, r sql.MySQLRange) []any {
	// Find the index.
	t.Helper()
	indexes, err := table.GetIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(indexes, func(index sql.Index) bool { return index.ID() == name })
	if at < 0 {
		t.Fatalf("no index %s", name)
	}

	// Read each partition of the lookup.
	parts, err := table.LookupPartitions(ctx, sql.IndexLookup{Index: indexes[at], Ranges: sql.MySQLRangeCollection{r}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []any
	for {
		part, err := parts.Next(ctx)
		if err == io.EOF {
			return ids
		}
		if err != nil {
			t.Fatal(err)
		}
		rows, err := table.PartitionRows(ctx, part)
		if err != nil {
			t.Fatal(err)
		}
		read, err := sql.RowIterToRows(ctx, rows)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range read {
			ids = append(ids, row[0])
		}
	}
}

// TestCharBoundKeepsLowTextOfAnyType bounds a CHAR column by a value that ends in
// a space and is not a string.
func TestCharBoundKeepsLowTextOfAnyType(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Store a value whose key is above the bound's trimmed text.
		ctx, _, table := openEditorTestTable(t, format, "a",
			"CREATE TABLE a (id BIGINT PRIMARY KEY, c CHAR(4), KEY by_c (c))",
			"INSERT INTO a VALUES (1, 'a\\t'), (2, 'a'), (3, 'b')")
		typ := table.schema.Schema[1].Type
		for _, bound := range []any{"a ", []byte("a "), wrappedText("a ")} {
			// The component stays open above, and closed below.
			if got := format.boundComponent(ctx, typ, bound, false); got != nil {
				t.Errorf("%T: upper bound %x, want an open one", bound, got)
			}
			if got := format.boundComponent(ctx, typ, bound, true); got == nil {
				t.Errorf("%T: lower bound is open", bound)
			}

			// The lookup finds the low text.
			for name, column := range map[string]sql.MySQLRangeColumnExpr{
				"<=": sql.LessOrEqualRangeColumnExpr(bound, typ), "<": sql.LessThanRangeColumnExpr(bound, typ),
			} {
				if ids := lookupIDs(t, ctx, table, "by_c", sql.MySQLRange{column}); !slices.Contains(ids, any(int64(1))) {
					t.Errorf("c %s %T(%q) reads %v without the low text", name, bound, bound, ids)
				}
			}
		}
	})
}

// TestLookupKeepsUnconvertiblePoint looks up a value that its column's type
// cannot represent. The lookup must read what the points before it select, for
// the engine to filter as it filters a scan.
func TestLookupKeepsUnconvertiblePoint(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Index a time column, which refuses some text.
		ctx, _, table := openEditorTestTable(t, format, "a",
			"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, at DATETIME, KEY by_at (at), KEY by_k_at (k, at))",
			"INSERT INTO a VALUES (1, 1, '2020-01-01'), (2, 1, '2021-01-01'), (3, 2, '2022-01-01')")
		if _, _, err := table.meta.keyColumns([]int{2}, nil).encodePoints(ctx, sql.Row{"no time"}); err == nil {
			t.Fatal("the column converts the probe")
		}

		// Probe it alone and after a point that converts.
		bad := sql.ClosedRangeColumnExpr("no time", "no time", types.LongText)
		one := sql.ClosedRangeColumnExpr(int64(1), int64(1), types.Int64)
		if ids := lookupIDs(t, ctx, table, "by_at", sql.MySQLRange{bad}); !slices.Equal(ids, []any{int64(1), int64(2), int64(3)}) {
			t.Errorf("lookup reads %v, want every row", ids)
		}
		if ids := lookupIDs(t, ctx, table, "by_k_at", sql.MySQLRange{one, bad}); !slices.Equal(ids, []any{int64(1), int64(2)}) {
			t.Errorf("lookup reads %v, want the rows of the first point", ids)
		}
	})
}
