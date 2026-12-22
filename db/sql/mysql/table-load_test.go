package mysql

import (
	"context"
	"fmt"
	"iter"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block/blob"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	sql_driver "github.com/s4wave/spacewave/db/sql/driver"
)

// loadTableStatements create the table that the load tests fill.
var loadTableStatements = []string{
	"CREATE TABLE a (id BIGINT PRIMARY KEY AUTO_INCREMENT, k BIGINT, v LONGTEXT NOT NULL)",
	"CREATE INDEX by_k ON a (k)",
	"CREATE UNIQUE INDEX by_v ON a (v(64))",
}

// loadRowValues returns row n of the load tests, in key order. Some rows have a
// NULL, a value on its own pages, or a value in chunks.
func loadRowValues(n int) sql.Row {
	body := fmt.Sprintf("%08x", uint32(n)*2654435761) //nolint:gosec
	switch n {
	case 50:
		body += strings.Repeat("0123456789", 500)
	case 60:
		body += strings.Repeat("abcdefghijklmnop", blob.DefRawHighWaterMark/16+1)
	}
	row := sql.Row{int64(n*3 + 1), int64(n % 97), body}
	if n%10 == 0 {
		row[1] = nil
	}
	return row
}

// sequence yields each row without an error.
func sequence(rows ...sql.Row) iter.Seq2[sql.Row, error] {
	return func(yield func(sql.Row, error) bool) {
		for _, row := range rows {
			if !yield(row, nil) {
				return
			}
		}
	}
}

// loadMysqlTx loads rows into table a of database and commits. A failed load is
// followed by a commit of its transaction, which must write nothing.
func loadMysqlTx(t *testing.T, ctx context.Context, database *Mysql, rows iter.Seq2[sql.Row, error]) error {
	t.Helper()
	tx, err := database.NewMysqlTransaction(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	loadErr := tx.LoadTable(ctx, "probe", "A", rows)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return loadErr
}

// TestLoadTableMatchesInserts requires a loaded table to have the root that
// inserting the same rows in a random order gives, whether the index entries
// sort in memory or in files.
func TestLoadTableMatchesInserts(t *testing.T) {
	// Insert the rows in a random order.
	ctx := t.Context()
	const count = 3000
	rows := make([]sql.Row, count)
	for i := range rows {
		rows[i] = loadRowValues(i)
	}
	inserted := &indexTestRoot{store: block_mock.NewMockStore(0)}
	database := NewMysql(inserted, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	runMysqlTx(t, ctx, database, true, loadTableStatements...)
	db := sql_driver.NewSqlDb(database, "/probe")
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range rand.New(rand.NewPCG(1, 2)).Perm(count) {
		if _, err := tx.ExecContext(ctx, "INSERT INTO a VALUES (?, ?, ?)", rows[i]...); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Load them, with 32-bit keys that the column type widens.
	dir := t.TempDir()
	loaded := &indexTestRoot{store: block_mock.NewMockStore(0)}
	database = NewMysql(loaded, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES), WithSortDir(dir))
	runMysqlTx(t, ctx, database, true, loadTableStatements...)
	if err := loadMysqlTx(t, ctx, database, func(yield func(sql.Row, error) bool) {
		for _, row := range rows {
			if !yield(sql.Row{int32(row[0].(int64)), row[1], row[2]}, nil) { //nolint:gosec
				return
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !loaded.ref.EqualsRef(inserted.ref) {
		t.Fatal("loaded table differs from the inserted one")
	}

	// The sorts leave no file, and the next row continues the counter.
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("sort directory holds %d entries, error %v", len(left), err)
	}
	runMysqlTx(t, ctx, database, true, "INSERT INTO a (k, v) VALUES (1, 'next')")
	reader := sql_driver.NewSqlDb(NewMysql(loaded, nil), "/probe")
	defer reader.Close()
	want := []string{fmt.Sprint(rows[count-1][0].(int64) + 1)}
	if got := queryStrings(t, ctx, reader, "SELECT id FROM a WHERE v = 'next'"); !slices.Equal(got, want) {
		t.Fatalf("id after the load %v, want %v", got, want)
	}

	// Every value reads back from the store the load wrote to.
	want = want[:0]
	for _, row := range rows {
		want = append(want, row[2].(string))
	}
	if got := queryStrings(t, ctx, reader, "SELECT v FROM a WHERE v <> 'next' ORDER BY id"); !slices.Equal(got, want) {
		t.Fatalf("loaded values differ from the source's: %d rows, want %d", len(got), len(want))
	}
}

// isEngineError reports whether err wraps an engine error of kind.
func isEngineError(err error, kind interface{ Is(error) bool }) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if kind.Is(err) {
			return true
		}
	}
	return false
}

// TestLoadTableRefusals requires a load that fails partway to leave the
// database's root as it was.
func TestLoadTableRefusals(t *testing.T) {
	// Name each refused stream and its error.
	broken := errors.New("source failed")
	ctx, cancel := context.WithCancel(t.Context())
	for name, test := range map[string]struct {
		// rows are the rows to load.
		rows iter.Seq2[sql.Row, error]
		// refused reports whether an error is the expected one.
		refused func(error) bool
	}{
		"descending": {
			sequence(sql.Row{2, 1, "a"}, sql.Row{1, 1, "b"}),
			func(err error) bool { return errors.Is(err, kvtx_block_pagetree.ErrUnsortedKeys) },
		},
		"repeated": {
			sequence(sql.Row{1, 1, "a"}, sql.Row{1, 1, "b"}),
			func(err error) bool { return errors.Is(err, kvtx_block_pagetree.ErrUnsortedKeys) },
		},
		"duplicate unique value": {
			sequence(sql.Row{1, 1, "a"}, sql.Row{2, 1, "b"}, sql.Row{3, 1, "a"}),
			func(err error) bool { return isEngineError(err, sql.ErrDuplicateEntry) },
		},
		"null": {
			sequence(sql.Row{1, 1, nil}),
			func(err error) bool { return isEngineError(err, sql.ErrInsertIntoNonNullableProvidedNull) },
		},
		"missing column": {
			sequence(sql.Row{1, 1}),
			func(err error) bool { return isEngineError(err, sql.ErrInvalidColumnNumber) },
		},
		"source error": {
			func(yield func(sql.Row, error) bool) {
				if yield(sql.Row{1, 1, "a"}, nil) {
					yield(nil, broken)
				}
			},
			func(err error) bool { return errors.Is(err, broken) },
		},
		"canceled": {
			func(yield func(sql.Row, error) bool) {
				if yield(sql.Row{1, 1, "a"}, nil) {
					cancel()
					yield(sql.Row{2, 1, "b"}, nil)
				}
			},
			func(err error) bool { return errors.Is(err, context.Canceled) },
		},
	} {
		// Load into an empty table and compare the committed root.
		root := &indexTestRoot{store: block_mock.NewMockStore(0)}
		database := NewMysql(root, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
		runMysqlTx(t, t.Context(), database, true, loadTableStatements...)
		before := root.ref
		loadCtx := t.Context()
		if name == "canceled" {
			loadCtx = ctx
		}
		if err := loadMysqlTx(t, loadCtx, database, test.rows); err == nil || !test.refused(err) {
			t.Errorf("%s: unexpected error %v", name, err)
		}
		if !root.ref.EqualsRef(before) {
			t.Errorf("%s: a refused load changed the database", name)
		}
	}
}

// TestLoadTableRequiresEmptyPageTable refuses the tables a load cannot build.
func TestLoadTableRequiresEmptyPageTable(t *testing.T) {
	const rows, pages = TableFormat_TABLE_FORMAT_ROW_BLOCKS, TableFormat_TABLE_FORMAT_PAGES
	for name, test := range map[string]struct {
		// format is the table's format.
		format TableFormat
		// setup creates the table.
		setup []string
	}{
		"filled":     {pages, append(slices.Clone(loadTableStatements), "INSERT INTO a VALUES (1, 1, 'a')")},
		"row blocks": {rows, loadTableStatements},
		"keyless":    {pages, []string{"CREATE TABLE a (id BIGINT, k BIGINT, v BIGINT)"}},
		"missing":    {pages, []string{"CREATE TABLE b (id BIGINT PRIMARY KEY)"}},
	} {
		database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(test.format))
		runMysqlTx(t, t.Context(), database, true, test.setup...)
		if err := loadMysqlTx(t, t.Context(), database, sequence(sql.Row{5, 5, "5"})); err == nil {
			t.Errorf("%s: load was accepted", name)
		}
	}

	// Refuse a table whose only row is in the transaction's held trees.
	ctx, _, table := openEditorTestTable(t, pages, "a",
		append(slices.Clone(loadTableStatements), "INSERT INTO a VALUES (1, 1, 'a')")...)
	if err := table.load(ctx, sequence(sql.Row{5, 5, "5"})); !errors.Is(err, ErrTableNotEmpty) {
		t.Errorf("load over an uncommitted row returned %v, want %v", err, ErrTableNotEmpty)
	}
}

// TestBulkBuildsWriteEachPageOnce bounds the bytes that a load and an index
// build write by the bytes they store.
func TestBulkBuildsWriteEachPageOnce(t *testing.T) {
	// Load a table with one index.
	ctx := t.Context()
	store := &countingStore{StoreOps: block_mock.NewMockStore(0)}
	database := NewMysql(&indexTestRoot{store: store}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	runMysqlTx(t, ctx, database, true,
		"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64))", "CREATE INDEX by_k ON a (k)")
	const count, rowBytes, entryBytes = 20000, 45, 21
	store.bytes.Store(0)
	if err := loadMysqlTx(t, ctx, database, func(yield func(sql.Row, error) bool) {
		for i := range int64(count) {
			if !yield(sql.Row{i, i * 7919 % count, fmt.Sprintf("value %016d", i)}, nil) {
				return
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.bytes.Load(); got > 2*count*(rowBytes+entryBytes) {
		t.Errorf("load wrote %d bytes for %d rows", got, count)
	}

	// Build a second index over the stored rows.
	store.bytes.Store(0)
	runMysqlTx(t, ctx, database, true, "CREATE INDEX by_k2 ON a (k)")
	if got := store.bytes.Load(); got > 2*count*entryBytes {
		t.Errorf("index build wrote %d bytes for %d entries", got, count)
	}
}
