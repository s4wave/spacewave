package mysql

import (
	"slices"
	"strings"
	"testing"

	stdsql "database/sql"

	"github.com/s4wave/spacewave/db/block/blob"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	sql_driver "github.com/s4wave/spacewave/db/sql/driver"
)

// storedTableFormats returns the format of every table in the committed root,
// ordered by database and table.
func storedTableFormats(t *testing.T, database *Mysql) []TableFormat {
	// Open the committed root.
	t.Helper()
	tx, err := database.NewMysqlTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Read each table's root.
	var formats []TableFormat
	for _, name := range tx.root.GetDatabases() {
		db, err := tx.OpenDatabase(t.Context(), name.GetName(), false)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range db.root.GetTables() {
			handle, _, err := db.GetTableInsensitive(nil, table.GetName())
			if err != nil {
				t.Fatal(err)
			}
			formats = append(formats, handle.(*Table).root.GetFormat())
		}
	}
	return formats
}

// TestTableFormatFollowsStore keeps the format a store recorded, and takes the
// requested format only before the store has a database.
func TestTableFormatFollowsStore(t *testing.T) {
	const rows, pages = TableFormat_TABLE_FORMAT_ROW_BLOCKS, TableFormat_TABLE_FORMAT_PAGES
	for name, test := range map[string]struct {
		// create and reopen are the options of the first and second handle.
		create, reopen []Option
		// want is the format of a table from each handle.
		want TableFormat
	}{
		"default":           {nil, []Option{WithTableFormat(pages)}, rows},
		"pages":             {[]Option{WithTableFormat(pages)}, nil, pages},
		"pages, rows asked": {[]Option{WithTableFormat(pages)}, []Option{WithTableFormat(rows)}, pages},
		"rows, pages asked": {[]Option{WithTableFormat(rows)}, []Option{WithTableFormat(pages)}, rows},
	} {
		t.Run(name, func(t *testing.T) {
			// Create a table from each handle and write to the first one from both.
			root := &indexTestRoot{store: block_mock.NewMockStore(0)}
			runMysqlTx(t, t.Context(), NewMysql(root, nil, test.create...), true,
				"CREATE TABLE a (id BIGINT PRIMARY KEY)", "INSERT INTO a VALUES (1)")
			database := NewMysql(root, nil, test.reopen...)
			runMysqlTx(t, t.Context(), database, true,
				"CREATE TABLE b (id BIGINT PRIMARY KEY)", "INSERT INTO a VALUES (2)", "INSERT INTO b SELECT id FROM a")

			// Both tables have the store's format and all rows.
			if formats := storedTableFormats(t, database); !slices.Equal(formats, []TableFormat{test.want, test.want}) {
				t.Fatalf("table formats %v, want both %v", formats, test.want)
			}
			db := sql_driver.NewSqlDb(database, "/probe")
			defer db.Close()
			if ids := queryStrings(t, t.Context(), db, "SELECT id FROM b ORDER BY id"); !slices.Equal(ids, []string{"1", "2"}) {
				t.Fatalf("copied ids %v, want 1 and 2", ids)
			}
		})
	}
}

// TestUnknownTableFormatRefused refuses to open a table in a format from a
// later version.
func TestUnknownTableFormatRefused(t *testing.T) {
	_, _, table := openEditorTestTable(t, TableFormat_TABLE_FORMAT_PAGES, "a", "CREATE TABLE a (id BIGINT PRIMARY KEY)")
	root := table.root.CloneVT()
	root.Format = 99
	if err := table.loadRootState(t.Context(), root); err == nil {
		t.Fatal("table in an unknown format opened")
	}
}

// TestTableWritesSurviveCommit writes rows of every stored size in one
// transaction, through several spellings of the table's name and around an
// index and a column change, and reads them back from a new handle.
func TestTableWritesSurviveCommit(t *testing.T) { inTableFormats(t, testTableWritesSurviveCommit) }

// testTableWritesSurviveCommit runs TestTableWritesSurviveCommit on tables stored in format.
func testTableWritesSurviveCommit(t *testing.T, format TableFormat) {
	// Write short, long and chunked rows in one transaction.
	ctx := t.Context()
	root := &indexTestRoot{store: block_mock.NewMockStore(0)}
	long := strings.Repeat("0123456789", 500)
	chunked := strings.Repeat("abcdefghijklmnop", blob.DefRawHighWaterMark/16+1)
	runMysqlTx(t, ctx, NewMysql(root, nil, WithTableFormat(format)), true,
		"CREATE TABLE Notes (id BIGINT PRIMARY KEY, tag BIGINT, body LONGTEXT)",
		"INSERT INTO notes VALUES (1, 10, 'short')",
		"INSERT INTO NOTES VALUES (2, 10, '"+long+"')",
		"INSERT INTO Notes VALUES (3, 20, '"+chunked+"')",
		"CREATE INDEX by_tag ON notes (tag)",
		"INSERT INTO Notes VALUES (4, 20, 'after index')",
		"UPDATE NOTES SET tag = 30 WHERE id = 1",
		"ALTER TABLE notes ADD COLUMN extra BIGINT",
		"INSERT INTO notes VALUES (5, 20, 'after alter', 7)",
		"DELETE FROM Notes WHERE id = 4",
	)

	// Read them by scan, key and index from a handle that has only the root.
	db := sql_driver.NewSqlDb(NewMysql(root, nil), "/probe")
	defer db.Close()
	for _, test := range []struct {
		query string
		want  []string
	}{
		{"SELECT body FROM notes ORDER BY id", []string{"short", long, chunked, "after alter"}},
		{"SELECT body FROM notes WHERE id = 3", []string{chunked}},
		{"SELECT id FROM notes WHERE tag = 20 ORDER BY id", []string{"3", "5"}},
		{"SELECT id FROM notes WHERE tag = 10", []string{"2"}},
		{"SELECT id FROM notes WHERE tag = 30", []string{"1"}},
	} {
		if got := queryStrings(t, ctx, db, test.query); !slices.Equal(got, test.want) {
			t.Errorf("%s returned %d rows that differ from the %d written", test.query, len(got), len(test.want))
		}
	}

	// A failed statement in a later transaction leaves its earlier writes alone.
	tx, err := db.BeginTx(ctx, &stdsql.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO notes VALUES (6, 40, 'kept', NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO notes VALUES (7, 40, 'undone', NULL), (6, 40, 'duplicate', NULL)"); err == nil {
		t.Fatal("duplicate key accepted")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := queryStrings(t, ctx, db, "SELECT id FROM notes WHERE tag = 40"); !slices.Equal(got, []string{"6"}) {
		t.Fatalf("ids after a failed statement %v, want 6", got)
	}

	// A discarded transaction leaves no write.
	tx, err = db.BeginTx(ctx, &stdsql.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM notes"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := queryStrings(t, ctx, db, "SELECT COUNT(*) FROM notes"); !slices.Equal(got, []string{"5"}) {
		t.Fatalf("rows after a rollback %v, want 5", got)
	}
}

// TestPageTableCommitWritesFewBlocks bounds the blocks one inserted row adds to
// a table with two indexes, and checks the count grows slowly with the table.
func TestPageTableCommitWritesFewBlocks(t *testing.T) {
	// Count the blocks written by one-row commits at two table sizes.
	ctx := t.Context()
	store := &countingStore{StoreOps: block_mock.NewMockStore(0)}
	database := NewMysql(&indexTestRoot{store: store}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	runMysqlTx(t, ctx, database, true,
		"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64))",
		"CREATE INDEX by_k ON a (k)", "CREATE INDEX by_v ON a (v)")
	const commits = 10
	rows := 0
	for _, size := range []int{1000, 10000} {
		runMysqlTx(t, ctx, database, true, insertScattered(rows, size-rows))
		rows = size
		store.puts.Store(0)
		for range commits {
			runMysqlTx(t, ctx, database, true, insertScattered(rows, 1))
			rows++
		}

		// Each commit rewrites one page per level in the row tree and both indexes,
		// besides the table, database and store roots.
		if per := float64(store.puts.Load()) / commits; per > 20 {
			t.Errorf("one row in a table of %d wrote %.1f blocks, want at most 20", size, per)
		}
	}
}
