package mysql

import (
	"math"
	"slices"
	"strings"
	"testing"

	sqle "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/block"
)

// TestProjectedReadsMatchWholeRows reads columns that index entries hold, some
// of which the entries cannot give back exactly, and compares them with a table
// that has no index to read them from.
func TestProjectedReadsMatchWholeRows(t *testing.T) {
	inTableFormats(t, testProjectedReadsMatchWholeRows)
}

// testProjectedReadsMatchWholeRows runs TestProjectedReadsMatchWholeRows on
// tables stored in format.
func testProjectedReadsMatchWholeRows(t *testing.T, format TableFormat) {
	// Hold every kind of value an index entry can, and rows without values.
	columns := "(id VARCHAR(40) PRIMARY KEY, kind BIGINT, small TINYINT, big BIGINT UNSIGNED, ratio DOUBLE, half FLOAT, word VARCHAR(40), fixed CHAR(8), folded VARCHAR(40) COLLATE utf8mb4_0900_ai_ci, price DECIMAL(10,2), data VARBINARY(20), note TEXT"
	values := `INSERT INTO runs VALUES
		('a', 1, -5, 18446744073709551615, -1.5, 0.25, 'ascii', 'pad', 'Fold', 1.10, 'x\0y', 'n1'),
		('b', 1, 127, 0, 0.0, -0.1, '', '', 'fold', -2.00, '', 'n2'),
		('é', 1, 0, 9223372036854775808, 1e300, 3.5, 'naïve 日本 😀', 'é', 'FOLD', 0.00, 'z', 'n3'),
		('\0', 1, 1, 7, -1e-300, -3.5, 'nul\0inside', 'q', 'É', 3.30, '\0', 'n4'),
		('d', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL),
		('e', 2, 3, 4, 5, 6, '~', '~', '~', 7.77, '~', 'n5')`
	secondary := []string{
		"kind, small, big", "kind, ratio, half", "kind, word", "kind, fixed", "kind, folded", "kind, price", "kind, data", "kind, note(1)",
	}
	keys := ""
	for i, key := range secondary {
		keys += ", KEY k" + string(rune('0'+i)) + " (" + key + ")"
	}
	ctx, engine, _ := openEditorTestTable(t, format, "runs",
		"CREATE TABLE runs "+columns+keys+")", values,
		"CREATE TABLE plain "+columns+")", strings.Replace(values, "runs", "plain", 1),
	)

	// Read each index's columns, with and without the row key, and one column
	// that no index holds whole.
	filters := []string{"kind = 1", "kind >= 1", "kind IS NULL", "kind = 1 AND id > 'a'"}
	for i, key := range secondary {
		held := strings.TrimSuffix(key, "(1)")
		for _, selected := range []string{held, held + ", id", "id", "COUNT(*)", held + ", note"} {
			for _, filter := range filters {
				from := " FROM runs FORCE INDEX (k" + string(rune('0'+i)) + ") WHERE " + filter
				got := queryRowStrings(t, ctx, engine, "SELECT "+selected+from)
				want := queryRowStrings(t, ctx, engine, "SELECT "+selected+" FROM plain WHERE "+filter)
				if !slices.Equal(got, want) {
					t.Errorf("SELECT %s%s: %q, want %q", selected, from, got, want)
				}
			}
		}
	}
}

// TestKeyValuesReadBack decodes the keys of values, or refuses those whose key
// also stands for another value.
func TestKeyValuesReadBack(t *testing.T) {
	// Name the values a key stands for alone, and the others.
	ctx, _, table := openEditorTestTable(t, TableFormat_TABLE_FORMAT_PAGES, "edges",
		"CREATE TABLE edges (n BIGINT PRIMARY KEY, u BIGINT UNSIGNED, f DOUBLE, s TEXT)")
	cases := []struct {
		ordinal int
		value   any
		exact   bool
	}{
		{0, int64(math.MinInt64), true},
		{0, int64(-1), true},
		{0, int64(0), true},
		{0, int64(math.MaxInt64), true},
		{1, uint64(math.MaxUint64), true},
		{2, math.Inf(-1), true},
		{2, -math.SmallestNonzeroFloat64, true},
		{2, math.MaxFloat64, true},
		{2, 0.0, false},
		{2, math.Copysign(0, -1), false},
		{3, "", true},
		{3, "\x00\x7e\x7f\u0080\u3fff\u4000\U0010ffff", true},
		{3, "kept \ufffd", false},
		{3, "cut \xff", false},
		{0, nil, true},
	}

	// Follow each value with another to check where it ends.
	for _, c := range cases {
		row := sql.Row{int64(9), uint64(9), 9.5, "nine"}
		row[c.ordinal] = c.value
		order := []int{c.ordinal, (c.ordinal + 1) % 4}
		key, _, err := table.meta.keyColumns(order, nil).encode(ctx, row)
		if err != nil {
			t.Fatal(err)
		}

		// Read both back.
		got := make(sql.Row, len(row))
		exact, err := readKey(table.schema.Schema, nil, got, order, key)
		if err != nil || exact != c.exact {
			t.Errorf("%#v: exact %v, %v, want %v", c.value, exact, err, c.exact)
			continue
		}
		if exact && (got[order[0]] != c.value || got[order[1]] != row[order[1]]) {
			t.Errorf("%#v: read %#v", c.value, got)
		}

		// Refuse every shorter key without reading past its end.
		for n := range key {
			if exact, err := readKey(table.schema.Schema, nil, got, order, key[:n]); exact && err == nil {
				t.Errorf("%#v: read %d of %d bytes", c.value, n, len(key))
			}
		}
	}
}

// TestCoveredReadsSkipRows reads a query's columns from index entries without
// opening the rows they name.
func TestCoveredReadsSkipRows(t *testing.T) {
	database := storeRuns(t, 16000)
	blocks := func(query string) int {
		// Open a transaction that has read nothing.
		log := block.NewAccessLogger()
		ctx := sql.NewContext(block.WithAccessLogger(t.Context(), log))
		ctx.SetCurrentDatabase("probe")
		tx, err := database.NewMysqlTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		provider, err := tx.BuildDatabaseProvider(ctx)
		if err != nil {
			t.Fatal(err)
		}

		// Count the distinct blocks the query reads.
		engine := sqle.NewDefault(provider)
		if _, err := queryIndexTest(engineContext(ctx, engine), engine, query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		seen := make(map[string]struct{})
		for _, access := range log.Snapshot().GetAccesses() {
			seen[access.GetRef().MarshalString()] = struct{}{}
		}
		return len(seen)
	}

	// The matches lie across every leaf of the rows, so following them would read
	// at least what a scan reads. They fill a fifth of the index's leaves.
	scan := blocks("SELECT * FROM runs IGNORE INDEX (by_course)")
	for _, query := range []string{
		"SELECT COUNT(*) FROM runs WHERE course = 3",
		"SELECT id, took FROM runs WHERE course = 3",
		"SELECT took, COUNT(*) FROM runs WHERE course = 3 GROUP BY took",
	} {
		if covered := blocks(query); covered >= scan {
			t.Errorf("%s: %d blocks, want fewer than the %d that hold the rows", query, covered, scan)
		} else {
			t.Logf("%s: %d blocks, %d hold the rows", query, covered, scan)
		}
	}
}
