package mysql

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_store_test "github.com/s4wave/spacewave/db/block/store/test"
)

// readSetStore records the blocks read from a store and hides chosen ones.
type readSetStore struct {
	block.StoreOps
	// mtx guards reads, because a comparison loads blocks concurrently.
	mtx sync.Mutex
	// reads counts the reads of each block by its reference.
	reads map[string]int
	// hidden names the blocks the store claims not to hold.
	hidden map[string]bool
}

// GetBlock records the read and serves the block unless it is hidden.
func (s *readSetStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	name := ref.MarshalString()
	s.mtx.Lock()
	s.reads[name]++
	s.mtx.Unlock()
	if s.hidden[name] {
		return nil, false, nil
	}
	return s.StoreOps.GetBlock(ctx, ref)
}

// readChanges returns the changes of table a from older to the committed root,
// one line each, sorted.
func readChanges(t *testing.T, database *Mysql, older *block.BlockRef) ([]string, error) {
	// Open the committed root.
	t.Helper()
	tx, err := database.NewMysqlTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Describe each change.
	var changes []string
	for change, err := range tx.ChangedRows(t.Context(), older, "probe", "a") {
		if err != nil {
			return nil, err
		}
		changes = append(changes, fmt.Sprint(change.Before, " to ", change.After))
	}
	slices.Sort(changes)
	return changes, nil
}

// rootRef returns the store's committed root.
func rootRef(t *testing.T, database *Mysql) *block.BlockRef {
	t.Helper()
	tx, err := database.NewMysqlTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	return tx.RootRef()
}

// readRowsByKey returns the rows of table a at the committed root by the first
// column.
func readRowsByKey(t *testing.T, database *Mysql) map[any]sql.Row {
	// Open the table.
	t.Helper()
	tx, err := database.NewMysqlTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	ctx := sql.NewContext(t.Context())
	table, err := tx.openTable(ctx, "probe", "a")
	if err != nil {
		t.Fatal(err)
	}

	// Collect its rows.
	rows := make(map[any]sql.Row)
	if err := table.walkRows(ctx, func(row sql.Row) error {
		rows[row[0]] = row
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

// compareRows returns the changes between two full reads, as readChanges does.
func compareRows(before, after map[any]sql.Row) []string {
	// List the rows that were changed or deleted.
	var changes []string
	for key, old := range before {
		if row := after[key]; fmt.Sprint(old) != fmt.Sprint(row) {
			changes = append(changes, fmt.Sprint(old, " to ", row))
		}
	}

	// List the rows that were inserted.
	for key, row := range after {
		if before[key] == nil {
			changes = append(changes, fmt.Sprint(sql.Row(nil), " to ", row))
		}
	}
	slices.Sort(changes)
	return changes
}

// TestChangedRowsMatchFullComparison checks the changes between every pair of
// roots in a random history against a comparison of all their rows.
func TestChangedRowsMatchFullComparison(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Start from an empty table with an index.
		random := rand.New(rand.NewPCG(1, 2))
		database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(format))
		runMysqlTx(t, t.Context(), database, true,
			"CREATE TABLE a (id BIGINT PRIMARY KEY, n BIGINT, body LONGTEXT)", "CREATE INDEX by_n ON a (n)")
		refs := []*block.BlockRef{rootRef(t, database)}
		contents := []map[any]sql.Row{{}}

		// Commit random mutations, some with values stored outside the row.
		chunked := strings.Repeat("abcdefghijklmnop", blob.DefRawHighWaterMark/16+1)
		for range 8 {
			var statements []string
			for range 1 + random.IntN(30) {
				id, n := random.IntN(400), random.IntN(50)
				body := fmt.Sprint("text ", n)
				if n == 0 {
					body = chunked
				}
				statements = append(statements, []string{
					fmt.Sprintf("REPLACE INTO a VALUES (%d, %d, '%s')", id, n, body),
					fmt.Sprintf("UPDATE a SET n = %d WHERE id BETWEEN %d AND %d", n, id, id+20),
					fmt.Sprintf("DELETE FROM a WHERE id BETWEEN %d AND %d", id, id+3),
				}[random.IntN(3)])
			}
			runMysqlTx(t, t.Context(), database, true, statements...)
			refs, contents = append(refs, rootRef(t, database)), append(contents, readRowsByKey(t, database))
		}

		// Compare every pair of roots, in both directions.
		root := database.root.cursor
		for i := range refs {
			root.SetRootRef(refs[i])
			for j := range refs {
				got, err := readChanges(t, database, refs[j])
				if err != nil {
					t.Fatal(err)
				}
				if want := compareRows(contents[j], contents[i]); !slices.Equal(got, want) {
					t.Fatalf("root %d to %d: %d changes, want %d", j, i, len(got), len(want))
				}
			}
		}
	})
}

// TestChangedRowsReadOnePath bounds the blocks that finding one changed row reads
// at two table sizes, and stops early when the caller does.
func TestChangedRowsReadOnePath(t *testing.T) {
	// Fill the table.
	store := &readSetStore{StoreOps: block_mock.NewMockStore(0), reads: make(map[string]int)}
	database := NewMysql(&indexTestRoot{store: store}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	runMysqlTx(t, t.Context(), database, true, "CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64))")
	rows := 0
	for _, size := range []int{1000, 20000} {
		runMysqlTx(t, t.Context(), database, true, insertScattered(rows, size-rows))
		rows = size

		// Change one row and find it.
		older := rootRef(t, database)
		runMysqlTx(t, t.Context(), database, true, insertScattered(rows, 1))
		rows++
		clear(store.reads)
		changes, err := readChanges(t, database, older)
		if err != nil || len(changes) != 1 {
			t.Fatalf("changes %v (%v), want one", changes, err)
		}

		// Each root costs its store, database and table roots and one page a level.
		if reads := len(store.reads); reads > 14 {
			t.Errorf("one change in %d rows read %d blocks, want at most 14", size, reads)
		}
	}

	// A consumer may stop at the first of many changes.
	tx, err := database.NewMysqlTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	clear(store.reads)
	for _, err := range tx.ChangedRows(t.Context(), nil, "probe", "a") {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	if reads := len(store.reads); reads > 40 {
		t.Errorf("the first of %d changes read %d blocks", rows, reads)
	}
}

// TestChangedRowsSkipsUnchangedTable changes another table and requires that the
// comparison reads neither the table's root nor any of its pages.
func TestChangedRowsSkipsUnchangedTable(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Fill the table, then commit to another one.
		store := &readSetStore{StoreOps: block_mock.NewMockStore(0), reads: make(map[string]int)}
		database := NewMysql(&indexTestRoot{store: store}, nil, WithTableFormat(format))
		runMysqlTx(t, t.Context(), database, true,
			"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64))", insertScattered(0, 500),
			"CREATE TABLE b (id BIGINT PRIMARY KEY)")
		older := rootRef(t, database)
		runMysqlTx(t, t.Context(), database, true, "INSERT INTO b VALUES (1)")

		// Find no change in the roots of the store and the database alone.
		clear(store.reads)
		changes, err := readChanges(t, database, older)
		if err != nil || len(changes) != 0 {
			t.Fatalf("changes %v (%v), want none", changes, err)
		}
		if reads := len(store.reads); reads > 4 {
			t.Errorf("an unchanged table read %d blocks, want at most 4", reads)
		}
	})
}

// TestChangedRowsOfSingleEdits inserts, updates and deletes one row at a time in
// a page table of several levels, and requires exactly that row each time.
func TestChangedRowsOfSingleEdits(t *testing.T) {
	// Fill the table, with one row stored in a block of its own.
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	runMysqlTx(t, t.Context(), database, true,
		"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v LONGTEXT)", insertScattered(0, 20000))
	chunked := strings.Repeat("abcdefghijklmnop", blob.DefRawHighWaterMark/16+1)

	// Commit each edit and read it back.
	for _, edit := range []struct {
		// statement edits one row.
		statement string
		// want is the change it makes.
		want string
	}{
		{"INSERT INTO a VALUES (5, 1, 'new')", "[] to [5 1 new]"},
		{"UPDATE a SET v = 'newer' WHERE id = 5", "[5 1 new] to [5 1 newer]"},
		{"UPDATE a SET v = '" + chunked + "' WHERE id = 5", "[5 1 newer] to [5 1 " + chunked + "]"},
		{"UPDATE a SET k = 2 WHERE id = 5", "[5 1 " + chunked + "] to [5 2 " + chunked + "]"},
		{"DELETE FROM a WHERE id = 5", "[5 2 " + chunked + "] to []"},
	} {
		older := rootRef(t, database)
		runMysqlTx(t, t.Context(), database, true, edit.statement)
		changes, err := readChanges(t, database, older)
		if err != nil || !slices.Equal(changes, []string{edit.want}) {
			t.Fatalf("%.60s: %d changes and error %v, want %.60s", edit.statement, len(changes), err, edit.want)
		}
	}
}

// TestChangedRowsReportsMissingRoot hides each block that only the older root
// holds in turn, and requires a report rather than a wrong list.
func TestChangedRowsReportsMissingRoot(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Change rows across the table.
		store := &readSetStore{StoreOps: block_mock.NewMockStore(0), reads: make(map[string]int), hidden: make(map[string]bool)}
		database := NewMysql(&indexTestRoot{store: store}, nil, WithTableFormat(format))
		runMysqlTx(t, t.Context(), database, true,
			"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64))", insertScattered(0, 500))
		older := rootRef(t, database)
		runMysqlTx(t, t.Context(), database, true, "UPDATE a SET v = 'changed' WHERE k < 100")

		// List the compared blocks that the newer root does not share.
		clear(store.reads)
		readRowsByKey(t, database)
		newer := store.reads
		store.reads = make(map[string]int)
		if _, err := readChanges(t, database, older); err != nil {
			t.Fatal(err)
		}
		var only []string
		for name := range store.reads {
			if newer[name] == 0 {
				only = append(only, name)
			}
		}
		if len(only) < 4 {
			t.Fatalf("only %d blocks belong to the older root", len(only))
		}

		// Lose each one.
		for _, name := range only {
			store.hidden = map[string]bool{name: true}
			if changes, err := readChanges(t, database, older); !errors.Is(err, ErrChangesUnknown) {
				t.Fatalf("without block %s: %d changes and error %v, want %v", name, len(changes), err, ErrChangesUnknown)
			}
		}
	})
}

// TestKeepRootKeepsReplacedRootComparable replaces a kept root in a store that
// holds its blocks in memory, and sweeps all but the newer root. The replaced
// root compares until its release, and nothing is stored.
func TestKeepRootKeepsReplacedRootComparable(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Keep the first root through a read transaction.
		inner := block_mock.NewMockStore(0)
		pending := block.NewPendingStore(&block_store_test.HoldingStage{StoreOps: inner}, 1<<30)
		database := NewMysql(&indexTestRoot{store: pending}, nil, WithTableFormat(format))
		runMysqlTx(t, t.Context(), database, true,
			"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64))", insertScattered(0, 500))
		older := rootRef(t, database)
		tx, err := database.NewMysqlTransaction(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		release, err := tx.KeepRoot(t.Context())
		tx.Discard()
		if err != nil {
			t.Fatal(err)
		}

		// Replace it and sweep: the kept root still compares.
		runMysqlTx(t, t.Context(), database, true, "UPDATE a SET v = 'changed' WHERE k < 100")
		sweep := func() { pending.Sweep([]*block.BlockRef{rootRef(t, database)}, pending.SweepMark()) }
		sweep()
		changes, err := readChanges(t, database, older)
		if err != nil || len(changes) == 0 {
			t.Fatalf("read %d changes since the kept root: %v", len(changes), err)
		}
		if exists, err := inner.GetBlockExists(t.Context(), older); err != nil || exists {
			t.Fatalf("keeping the root stored it: %v, %v", exists, err)
		}

		// Release it and sweep: the reader must read everything again.
		release()
		sweep()
		if _, err := readChanges(t, database, older); !errors.Is(err, ErrChangesUnknown) {
			t.Fatalf("after the release: error %v, want %v", err, ErrChangesUnknown)
		}
	})
}

// TestChangedRowsAcrossDefinitions follows a table through its creation, a new
// index, a new column and its removal.
func TestChangedRowsAcrossDefinitions(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Yield all rows of a table that an empty or earlier root lacks.
		database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(format))
		runMysqlTx(t, t.Context(), database, true, "CREATE TABLE b (id BIGINT PRIMARY KEY)")
		absent := rootRef(t, database)
		runMysqlTx(t, t.Context(), database, true,
			"CREATE TABLE a (id BIGINT PRIMARY KEY, n BIGINT)", "INSERT INTO a VALUES (1, 10), (2, 20)")
		created := rootRef(t, database)
		for _, older := range []*block.BlockRef{nil, absent} {
			if changes, err := readChanges(t, database, older); err != nil || len(changes) != 2 {
				t.Fatalf("changes %v (%v), want both rows", changes, err)
			}
		}

		// An index and another table's writes change no row.
		runMysqlTx(t, t.Context(), database, true, "CREATE INDEX by_n ON a (n)", "INSERT INTO b VALUES (1)")
		if changes, err := readChanges(t, database, created); err != nil || len(changes) != 0 {
			t.Fatalf("changes %v (%v), want none", changes, err)
		}

		// A new column changes what every row holds.
		runMysqlTx(t, t.Context(), database, true, "ALTER TABLE a ADD COLUMN extra BIGINT")
		if _, err := readChanges(t, database, created); !errors.Is(err, ErrChangesUnknown) {
			t.Fatalf("error %v after a new column, want %v", err, ErrChangesUnknown)
		}

		// A dropped table is an error.
		runMysqlTx(t, t.Context(), database, true, "DROP TABLE a")
		if _, err := readChanges(t, database, created); !isEngineError(err, sql.ErrTableNotFound) {
			t.Fatalf("error %v after a drop, want a missing table", err)
		}

		// A write transaction refuses to compare.
		tx, err := database.NewMysqlTransaction(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		for _, err := range tx.ChangedRows(t.Context(), created, "probe", "b") {
			if err == nil {
				t.Fatal("a write transaction compared its rows")
			}
		}
	})
}
