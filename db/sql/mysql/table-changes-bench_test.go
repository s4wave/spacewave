package mysql

import (
	"fmt"
	"testing"

	sqle "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/sql"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// BenchmarkChangedRows reads the changes of a page table of 50,000 rows since an
// older root, when another table changed and when 1 and 50 scattered rows did.
// Each iteration opens the read transaction a watcher would hold.
func BenchmarkChangedRows(b *testing.B) {
	// Commit statements the way a SQL caller does.
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	commit := func(statements ...string) {
		// Open an engine over a write transaction.
		b.Helper()
		sqlCtx := sql.NewContext(b.Context())
		sqlCtx.SetCurrentDatabase("probe")
		tx, err := database.NewMysqlTransaction(sqlCtx, true)
		if err != nil {
			b.Fatal(err)
		}
		defer tx.Discard()

		// Bind it to the database.
		if _, err := tx.OpenDatabase(sqlCtx, "probe", true); err != nil {
			b.Fatal(err)
		}
		provider, err := tx.BuildDatabaseProvider(sqlCtx)
		if err != nil {
			b.Fatal(err)
		}
		engine := sqle.NewDefault(provider)

		// Run the statements and commit them.
		sqlCtx = engineContext(sqlCtx, engine)
		for _, statement := range statements {
			if _, err := queryIndexTest(sqlCtx, engine, statement); err != nil {
				b.Fatal(err)
			}
		}
		if err := tx.Commit(b.Context()); err != nil {
			b.Fatal(err)
		}
	}

	// Fill the table.
	const rows = 50000
	commit("CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64))", "CREATE TABLE b (id BIGINT PRIMARY KEY)")
	for first := 0; first < rows; first += 10000 {
		commit(insertScattered(first, 10000))
	}

	// Read the changes of each kind of commit.
	for i, changed := range []int{0, 1, 50} {
		// Commit the change once, since the benchmark function runs repeatedly.
		older := database.root.cursor.GetRef().GetRootRef()
		if changed == 0 {
			commit("INSERT INTO b VALUES (1)")
		} else {
			commit(insertScattered(rows*(i+1), changed))
		}

		// Read it from the newer root.
		b.Run(fmt.Sprintf("changed-%d", changed), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				tx, err := database.NewMysqlTransaction(b.Context(), false)
				if err != nil {
					b.Fatal(err)
				}
				var count int
				for _, err := range tx.ChangedRows(b.Context(), older, "probe", "a") {
					if err != nil {
						b.Fatal(err)
					}
					count++
				}
				tx.Discard()
				if count != changed {
					b.Fatalf("%d changes, want %d", count, changed)
				}
			}
		})
	}
}
