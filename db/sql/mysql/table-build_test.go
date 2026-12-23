package mysql

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	sqle "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// openProbe opens a transaction on the probe database with an engine over it.
func openProbe(t *testing.T, database *Mysql, write bool) (*sql.Context, *sqle.Engine, *Tx) {
	// Open the transaction and its database.
	t.Helper()
	ctx := sql.NewContext(t.Context())
	ctx.SetCurrentDatabase("probe")
	tx, err := database.NewMysqlTransaction(ctx, write)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tx.Discard)
	if _, err := tx.OpenDatabase(ctx, "probe", write); err != nil {
		t.Fatal(err)
	}

	// Build an engine over the transaction's databases.
	provider, err := tx.BuildDatabaseProvider(ctx)
	if err != nil {
		t.Fatal(err)
	}
	engine := sqle.NewDefault(provider)
	return engineContext(ctx, engine), engine, tx
}

// probeTable opens a table of the probe database.
func probeTable(t *testing.T, ctx *sql.Context, tx *Tx, name string) *Table {
	t.Helper()
	table, err := tx.openTable(ctx, "probe", name)
	if err != nil {
		t.Fatal(err)
	}
	if table == nil {
		t.Fatalf("no table %s", name)
	}
	return table
}

// TestFailedBuildsStageNothing commits after a bulk load, an index build or a
// column change that failed once it had written pages. The commit must store the
// blocks, and give the root, of one in which the statement never ran.
func TestFailedBuildsStageNothing(t *testing.T) {
	inTableFormats(t, testFailedBuildsStageNothing)
}

// testFailedBuildsStageNothing runs TestFailedBuildsStageNothing on tables stored
// in format.
func testFailedBuildsStageNothing(t *testing.T, format TableFormat) {
	// Give rows a value that a page tree stores on pages of its own, then a value
	// that each statement refuses.
	long := strings.Repeat("0", 6000)
	setup := []string{
		"CREATE TABLE full (id BIGINT PRIMARY KEY, k BIGINT, v LONGTEXT)",
		"CREATE TABLE bare (id BIGINT PRIMARY KEY, k BIGINT, v LONGTEXT, UNIQUE KEY by_k (k))",
	}
	values := make([]string, 1500)
	for i := range values {
		values[i] = fmt.Sprintf("(%d, %d, '%d')", i, i%1499, i)
	}
	setup = append(setup, "INSERT INTO full VALUES "+strings.Join(values, ","),
		"INSERT INTO full VALUES (5000, 5000, '1"+long+"'), (5001, 5001, 'word')")
	for name, fail := range map[string]func(ctx *sql.Context, engine *sqle.Engine, tx *Tx) error{
		"load": func(ctx *sql.Context, _ *sqle.Engine, tx *Tx) error {
			return tx.LoadTable(ctx, "probe", "bare", func(yield func(sql.Row, error) bool) {
				for i := range int64(3000) {
					if !yield(sql.Row{i, i % 2999, fmt.Sprint(i, long[:i%2000])}, nil) {
						return
					}
				}
			})
		},
		"index": func(ctx *sql.Context, engine *sqle.Engine, _ *Tx) error {
			_, err := queryIndexTest(ctx, engine, "CREATE UNIQUE INDEX by_k ON full (k)")
			return err
		},
		"alter": func(ctx *sql.Context, engine *sqle.Engine, _ *Tx) error {
			_, err := queryIndexTest(ctx, engine, "ALTER TABLE full MODIFY COLUMN v DATETIME")
			return err
		},
		"late alter": func(ctx *sql.Context, _ *sqle.Engine, tx *Tx) error {
			// Refuse the last row after the rewrite stored the others.
			table, err := tx.openTable(ctx, "probe", "full")
			if err != nil {
				return err
			}
			return table.rewriteRows(ctx, table.schema, "", "", func(row sql.Row) (sql.Row, error) {
				if row[0] == int64(5001) {
					return nil, errors.New("refused row")
				}
				return row, nil
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Commit one insert, with and without the failure before it.
			var puts, bytes [2]int64
			var refs [2]*block.BlockRef
			for i, failing := range []bool{false, true} {
				// Create the tables.
				store := &countingStore{StoreOps: block_mock.NewMockStore(0)}
				root := &indexTestRoot{store: store}
				database := NewMysql(root, nil, WithTableFormat(format))
				runMysqlTx(t, t.Context(), database, true, setup...)
				store.puts.Store(0)
				store.bytes.Store(0)

				// Fail, then use the transaction.
				ctx, engine, tx := openProbe(t, database, true)
				if failing {
					if err := fail(ctx, engine, tx); err == nil {
						t.Fatal("the statement succeeded")
					}
				}
				for _, table := range []string{"full", "bare"} {
					if _, err := queryIndexTest(ctx, engine, "INSERT INTO "+table+" VALUES (9000, 9000, 'after')"); err != nil {
						t.Fatal(err)
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				puts[i], bytes[i], refs[i] = store.puts.Load(), store.bytes.Load(), root.ref
			}

			// The failure left no trace.
			if puts[0] != puts[1] || bytes[0] != bytes[1] {
				t.Errorf("commit wrote %d blocks of %d bytes after the failure, want %d of %d", puts[1], bytes[1], puts[0], bytes[0])
			}
			if !refs[0].EqualsRef(refs[1]) {
				t.Error("the failure changed the committed root")
			}
		})
	}
}

// TestBuildsReadUncommittedRows loads, indexes and alters a table in one
// transaction, so that each build reads pages the one before it staged.
func TestBuildsReadUncommittedRows(t *testing.T) {
	// Load a table and change it before the commit.
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	ctx, engine, tx := openProbe(t, database, true)
	run := func(statement string) {
		if _, err := queryIndexTest(ctx, engine, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	// Load it, then have each statement read what the last one staged.
	run("CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v LONGTEXT)")
	const count = 2000
	long := strings.Repeat("0123456789", 700)
	if err := tx.LoadTable(ctx, "probe", "a", func(yield func(sql.Row, error) bool) {
		for i := range int64(count) {
			if !yield(sql.Row{i, i * 7919 % count, fmt.Sprint(i, long[:i%7*1000])}, nil) {
				return
			}
		}
	}); err != nil {
		t.Fatal(err)
	}

	run("CREATE UNIQUE INDEX by_k ON a (k)")
	run("INSERT INTO a VALUES (5000, 5000, 'x')")
	run("ALTER TABLE a ADD COLUMN extra INT DEFAULT 7")
	run("UPDATE a SET extra = 8 WHERE id = 5000")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Read it back from storage alone.
	ctx, engine, _ = openProbe(t, database, false)
	for query, want := range map[string]string{
		"SELECT COUNT(*), SUM(extra) FROM a":               fmt.Sprintf("[%d,%d]", count+1, 7*count+8),
		"SELECT id, LENGTH(v) FROM a WHERE k = 1919":       "[1,1001]",
		"SELECT SUM(LENGTH(v)) > 1000000 FROM a":           "[true]",
		"SELECT id, extra FROM a WHERE k = 5000":           "[5000,8]",
		"SELECT COUNT(*) FROM a FORCE INDEX (by_k)":        fmt.Sprintf("[%d]", count+1),
		"SELECT COUNT(*) FROM a WHERE k >= 0 AND k < 2000": fmt.Sprintf("[%d]", count),
	} {
		got := strings.Join(queryRowStrings(t, ctx, engine, query), " ")
		if strings.Trim(got, "[]") != strings.Trim(want, "[]") {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}

// TestCanceledSchemaChangeKeepsHeldWrites cancels statements that apply a table's
// held writes first, and expects the transaction to commit those writes.
func TestCanceledSchemaChangeKeepsHeldWrites(t *testing.T) {
	// Commit a table whose pages the transaction must read back.
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	runMysqlTx(t, t.Context(), database, true,
		"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64), KEY by_k (k))", insertScattered(0, 2000))

	// Hold a write, and cancel each statement.
	ctx, engine, tx := openProbe(t, database, true)
	if _, err := queryIndexTest(ctx, engine, "INSERT INTO a VALUES (1, 1, 'held')"); err != nil {
		t.Fatal(err)
	}
	table := probeTable(t, ctx, tx, "a")
	canceled, cancel := context.WithCancel(ctx.Context)
	cancel()
	stopped := ctx.WithContext(canceled)
	for name, change := range map[string]func() error{
		"create index": func() error {
			return table.CreateIndex(stopped, sql.IndexDef{Name: "by_v", Columns: []sql.IndexColumn{{Name: "v"}}})
		},
		"drop index": func() error { return table.DropIndex(stopped, "by_k") },
		"load":       func() error { return table.load(stopped, sequence()) },
	} {
		if err := change(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v, want %v", name, err, context.Canceled)
		}
	}

	// Write more, commit, and read both rows.
	if _, err := queryIndexTest(ctx, engine, "INSERT INTO a VALUES (2, 1, 'later')"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ctx, engine, _ = openProbe(t, database, false)
	want := []string{"[1,held]", "[2,later]"}
	if got := queryRowStrings(t, ctx, engine, "SELECT id, v FROM a WHERE id IN (1, 2)"); !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
}

// TestFailedFlushRefusesWrites expects a table whose held writes can no longer
// be applied to refuse further ones, and its transaction not to commit.
func TestFailedFlushRefusesWrites(t *testing.T) {
	// Fail the flush of a held write.
	ctx, engine, tx := openProbe(t, NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES)), true)
	for _, statement := range []string{"CREATE TABLE a (id BIGINT PRIMARY KEY)", "INSERT INTO a VALUES (1)"} {
		if _, err := queryIndexTest(ctx, engine, statement); err != nil {
			t.Fatal(err)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := probeTable(t, ctx, tx, "a").flushTrees(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("flush returned %v, want %v", err, context.Canceled)
	}

	// Neither a write nor the commit may pass as if it were stored.
	if _, err := queryIndexTest(ctx, engine, "INSERT INTO a VALUES (2)"); err == nil {
		t.Error("the table took a write it cannot store")
	}
	if err := tx.Commit(ctx); err == nil {
		t.Error("the transaction committed without a write it took")
	}
}
