package mysql

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/tx"
)

// TestSharedReadTransaction opens and reads tables from many goroutines on one
// read transaction. Run it with the race detector.
func TestSharedReadTransaction(t *testing.T) { inTableFormats(t, testSharedReadTransaction) }

// testSharedReadTransaction runs TestSharedReadTransaction on tables stored in
// format.
func testSharedReadTransaction(t *testing.T, format TableFormat) {
	// Commit several tables.
	const tables, rows, readers = 8, 40, 8
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(format))
	var setup []string
	for n := range tables {
		values := make([]string, rows)
		for i := range values {
			values[i] = fmt.Sprintf("(%d, %d, 'text %d')", i+1, i%7, i)
		}
		setup = append(setup,
			fmt.Sprintf("CREATE TABLE Shared%d (id BIGINT PRIMARY KEY AUTO_INCREMENT, k INT, v TEXT, KEY by_k (k))", n),
			fmt.Sprintf("INSERT INTO Shared%d VALUES %s", n, strings.Join(values, ",")))
	}
	runMysqlTx(t, t.Context(), database, true, setup...)
	shared, err := database.NewMysqlTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Discard()

	// Read every table under both spellings of its name.
	read := func(reader, n int) error {
		// Open the table.
		ctx := sql.NewContext(t.Context())
		db, err := shared.OpenDatabase(ctx, "probe", false)
		if err != nil {
			return err
		}
		name := fmt.Sprintf("Shared%d", (n+reader)%tables)
		if reader%2 == 0 {
			name = strings.ToLower(name)
		}
		found, ok, err := db.GetTableInsensitive(ctx, name)
		if err != nil || !ok {
			return errors.Errorf("open %s: %v, %v", name, ok, err)
		}

		// Scan it, and use the other calls that share its handle.
		count := 0
		if err := found.(*Table).walkRows(ctx, func(sql.Row) error { count++; return nil }); err != nil || count != rows {
			return errors.Errorf("%s: read %d rows, %v", name, count, err)
		}
		if _, err := found.(*Table).GetIndexes(ctx); err != nil {
			return err
		}
		if names, err := db.GetTableNames(ctx); err != nil || len(names) != tables || db.TableCount() != tables {
			return errors.Errorf("%d tables, %v", len(names), err)
		}
		if ref, err := shared.TableRef(ctx, "probe", fmt.Sprintf("Shared%d", n)); err != nil || ref.GetEmpty() {
			return errors.Errorf("reference %v, %v", ref, err)
		}
		return shared.Warm(ctx)
	}
	var wg sync.WaitGroup
	for reader := range readers {
		wg.Go(func() {
			for n := range tables {
				if err := read(reader, n); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()

	// The readers left the shared graph clean.
	if shared.bcs.IsDirty() {
		t.Error("reading marked the transaction's root for writing")
	}
}

// TestReadTransactionRefusesWrites changes tables through the handles of a read
// transaction, whose blocks other readers share.
func TestReadTransactionRefusesWrites(t *testing.T) {
	inTableFormats(t, testReadTransactionRefusesWrites)
}

// testReadTransactionRefusesWrites runs TestReadTransactionRefusesWrites on tables
// stored in format.
func testReadTransactionRefusesWrites(t *testing.T, format TableFormat) {
	// Open a stored table to read.
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(format))
	runMysqlTx(t, t.Context(), database, true,
		"CREATE TABLE a (id BIGINT PRIMARY KEY AUTO_INCREMENT, k BIGINT, KEY by_k (k))", "INSERT INTO a VALUES (1, 2)",
		"CREATE TABLE keyless (k BIGINT)", "INSERT INTO keyless VALUES (1)")
	ctx, engine, transaction := openProbe(t, database, false)
	db, err := transaction.OpenDatabase(ctx, "probe", false)
	if err != nil {
		t.Fatal(err)
	}
	table, keyless := probeTable(t, ctx, transaction, "a"), probeTable(t, ctx, transaction, "keyless")
	before := table.root.CloneVT()
	keylessBefore := keyless.root.CloneVT()

	// Refuse each change.
	editor := table.NewTableEditor(ctx)
	for name, change := range map[string]func() error{
		"insert":         func() error { return editor.Insert(ctx, sql.Row{int64(9), int64(9)}) },
		"insert keyless": func() error { return keyless.NewTableEditor(ctx).Insert(ctx, sql.Row{int64(9)}) },
		"update": func() error {
			return editor.Update(ctx, sql.Row{int64(1), int64(2)}, sql.Row{int64(1), int64(3)})
		},
		"delete":  func() error { return editor.Delete(ctx, sql.Row{int64(1), int64(2)}) },
		"counter": func() error { return editor.SetAutoIncrementValue(ctx, 50) },
		"reserve counter": func() error {
			_, err := table.GetNextAutoIncrementValue(ctx, uint64(50))
			return err
		},
		"create index": func() error {
			return table.CreateIndex(ctx, sql.IndexDef{Name: "x", Columns: []sql.IndexColumn{{Name: "k"}}})
		},
		"drop index":   func() error { return table.DropIndex(ctx, "by_k") },
		"rename index": func() error { return table.RenameIndex(ctx, "by_k", "other") },
		"add column": func() error {
			return table.AddColumn(ctx, &sql.Column{Name: "n", Type: table.schema.Schema[1].Type, Nullable: true}, nil)
		},
		"drop table":   func() error { return db.DropTable(ctx, "a") },
		"create table": func() error { return db.CreateTable(ctx, "b", table.schema, table.Collation(), "") },
	} {
		if err := change(); !errors.Is(err, tx.ErrNotWrite) {
			t.Errorf("%s returned %v, want %v", name, err, tx.ErrNotWrite)
		}
	}

	// The handles still describe the stored table.
	if next, err := table.GetNextAutoIncrementValue(ctx, nil); err != nil || next != 2 {
		t.Errorf("counter is %d, %v, want 2", next, err)
	}
	if !table.root.EqualVT(before) || !keyless.root.EqualVT(keylessBefore) || db.TableCount() != 2 {
		t.Error("a refused change altered the table")
	}
	if got := queryRowStrings(t, ctx, engine, "SELECT * FROM a"); !slices.Equal(got, []string{"[1,2]"}) {
		t.Errorf("rows %v", got)
	}
}

// TestDropTableIgnoresCase drops an open table under another spelling, with
// writes it still holds.
func TestDropTableIgnoresCase(t *testing.T) {
	inTableFormats(t, func(t *testing.T, format TableFormat) {
		// Hold a write in the table.
		database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(format))
		ctx, engine, tx := openProbe(t, database, true)
		for _, statement := range []string{
			"CREATE TABLE Mixed (id BIGINT PRIMARY KEY)", "CREATE TABLE other (id BIGINT PRIMARY KEY)",
			"INSERT INTO Mixed VALUES (1)", "INSERT INTO other VALUES (2)",
		} {
			if _, err := queryIndexTest(ctx, engine, statement); err != nil {
				t.Fatal(err)
			}
		}

		// Drop it in another case.
		db, err := tx.OpenDatabase(ctx, "probe", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.DropTable(ctx, "mIXED"); err != nil {
			t.Fatal(err)
		}
		if err := db.DropTable(ctx, "mixed"); !sql.ErrTableNotFound.Is(err) {
			t.Errorf("second drop returned %v", err)
		}
		if len(db.tbls) != 1 || db.tbls["other"] == nil {
			t.Errorf("open tables %v, want other alone", db.tbls)
		}

		// Create it again without its old row, and commit.
		if _, err := queryIndexTest(ctx, engine, "CREATE TABLE Mixed (id BIGINT PRIMARY KEY)"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		ctx, engine, _ = openProbe(t, database, false)
		if got := queryRowStrings(t, ctx, engine, "SELECT (SELECT COUNT(*) FROM Mixed), (SELECT COUNT(*) FROM other)"); !slices.Equal(got, []string{"[0,1]"}) {
			t.Errorf("row counts %v, want [0,1]", got)
		}
	})
}
