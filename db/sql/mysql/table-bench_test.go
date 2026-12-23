package mysql

import (
	"fmt"
	"strings"
	"testing"

	sqle "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/sql"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// tableBenchRows is the number of rows in the benchmarks' table.
const tableBenchRows = 1000

// openBenchTable commits a table of wide rows with four indexes, and opens it in
// a transaction.
func openBenchTable(b *testing.B, write bool) (*sql.Context, *Mysql, *Tx, *Table) {
	// Build the statements.
	b.Helper()
	values := make([]string, tableBenchRows)
	for i := range values {
		values[i] = fmt.Sprintf("(%d, %d, %d, %d, 1, '2024-01-02 03:04:05', 'name %d', 'text of row %d')", i+1, i%50, i%100, i, i, i)
	}
	statements := []string{
		"CREATE TABLE a (id BIGINT PRIMARY KEY AUTO_INCREMENT, k INT, small TINYINT, big BIGINT UNSIGNED, flag BOOLEAN, at DATETIME, name VARCHAR(40), note TEXT, " +
			"KEY by_k (k), KEY by_name (name), KEY by_at (at, small), UNIQUE KEY by_big (big))",
		"INSERT INTO a VALUES " + strings.Join(values, ","),
	}

	// Commit them.
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	open := func(write bool) (*sql.Context, *Tx) {
		// Open the table's database.
		ctx := sql.NewContext(b.Context())
		ctx.SetCurrentDatabase("probe")
		tx, err := database.NewMysqlTransaction(ctx, write)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := tx.OpenDatabase(ctx, "probe", write); err != nil {
			b.Fatal(err)
		}
		return ctx, tx
	}

	// Run them in one transaction.
	ctx, setup := open(true)
	provider, err := setup.BuildDatabaseProvider(ctx)
	if err != nil {
		b.Fatal(err)
	}
	engine := sqle.NewDefault(provider)
	for _, statement := range statements {
		if _, err := queryIndexTest(engineContext(ctx, engine), engine, statement); err != nil {
			b.Fatal(err)
		}
	}
	if err := setup.Commit(ctx); err != nil {
		b.Fatal(err)
	}
	setup.Discard()

	// Open the table that they stored.
	ctx, tx := open(write)
	b.Cleanup(tx.Discard)
	table, err := tx.openTable(ctx, "probe", "a")
	if err != nil {
		b.Fatal(err)
	}
	return ctx, database, tx, table
}

// drainBench reads rows to the end and returns their number.
func drainBench(b *testing.B, ctx *sql.Context, table sql.Table, parts sql.PartitionIter) int {
	// Open the only partition.
	part, err := parts.Next(ctx)
	if err != nil {
		b.Fatal(err)
	}
	rows, err := table.PartitionRows(ctx, part)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close(ctx)

	// Read every row.
	count := 0
	for {
		if _, err := rows.Next(ctx); err != nil {
			return count
		}
		count++
	}
}

// BenchmarkLoadTable opens a table handle over a decoded root.
func BenchmarkLoadTable(b *testing.B) {
	ctx, _, _, table := openBenchTable(b, false)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := LoadTable(ctx, "a", table.bcs); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDescribeIndexes asks a table what the planner asks of its indexes.
func BenchmarkDescribeIndexes(b *testing.B) {
	ctx, _, _, table := openBenchTable(b, false)
	b.ReportAllocs()
	for b.Loop() {
		// Describe each index.
		indexes, err := table.GetIndexes(ctx)
		if err != nil {
			b.Fatal(err)
		}
		for _, index := range indexes {
			_ = index.Expressions()
			_ = index.ColumnExpressionTypes(ctx)
			_ = index.PrefixLengths()
			_ = index.(sql.OrderedIndex).Order(ctx)
		}
	}
}

// BenchmarkProjectedScan reads three of eight columns of every row.
func BenchmarkProjectedScan(b *testing.B) {
	// Narrow the table.
	ctx, _, _, table := openBenchTable(b, false)
	projected, err := table.WithProjections(ctx, []string{"small", "flag", "k"})
	if err != nil {
		b.Fatal(err)
	}

	// Scan it.
	b.ReportAllocs()
	for b.Loop() {
		parts, err := projected.Partitions(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if count := drainBench(b, ctx, projected, parts); count != tableBenchRows {
			b.Fatalf("read %d rows", count)
		}
	}
}

// BenchmarkIndexLookup reads the twenty rows of one key through an index, with a
// column that the index holds or one that it lacks.
func BenchmarkIndexLookup(b *testing.B) {
	for name, column := range map[string]string{"covered": "id", "rows": "note"} {
		b.Run(name, func(b *testing.B) {
			// Narrow the table and describe the lookup.
			ctx, _, _, table := openBenchTable(b, false)
			projected, err := table.WithProjections(ctx, []string{column})
			if err != nil {
				b.Fatal(err)
			}
			indexes, err := table.GetIndexes(ctx)
			if err != nil {
				b.Fatal(err)
			}
			lookup := sql.IndexLookup{Index: indexes[1], Ranges: sql.MySQLRangeCollection{
				{sql.ClosedRangeColumnExpr(int32(7), int32(7), table.schema.Schema[1].Type)},
			}}

			// Read its rows.
			b.ReportAllocs()
			for b.Loop() {
				parts, err := projected.(sql.IndexedTable).LookupPartitions(ctx, lookup)
				if err != nil {
					b.Fatal(err)
				}
				if count := drainBench(b, ctx, projected, parts); count != tableBenchRows/50 {
					b.Fatalf("read %d rows", count)
				}
			}
		})
	}
}

// BenchmarkMoveIndexEntries updates a column that none of four indexes holds.
func BenchmarkMoveIndexEntries(b *testing.B) {
	// Read a row and change its note.
	ctx, _, _, table := openBenchTable(b, true)
	var row sql.Row
	if err := table.walkRows(ctx, func(read sql.Row) error { row = read; return nil }); err != nil {
		b.Fatal(err)
	}
	next := row.Copy()
	next[7] = "another note"
	key, err := table.rowKey(ctx, row)
	if err != nil {
		b.Fatal(err)
	}

	// Compare its index entries.
	b.ReportAllocs()
	for b.Loop() {
		if err := table.moveIndexEntries(ctx, row, key, next, key); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkReadQuery opens a transaction and runs a point query on it, as a
// client of a stored database does.
func BenchmarkReadQuery(b *testing.B) {
	// Leave the store without readers.
	_, database, tx, _ := openBenchTable(b, false)
	tx.Discard()

	// Query it from the start each time.
	b.ReportAllocs()
	for b.Loop() {
		// Open the transaction.
		ctx := sql.NewContext(b.Context())
		ctx.SetCurrentDatabase("probe")
		tx, err := database.NewMysqlTransaction(ctx, false)
		if err != nil {
			b.Fatal(err)
		}
		provider, err := tx.BuildDatabaseProvider(ctx)
		if err != nil {
			b.Fatal(err)
		}

		// Run the query.
		engine := sqle.NewDefault(provider)
		rows, err := queryIndexTest(engineContext(ctx, engine), engine, "SELECT name FROM a WHERE id = 500")
		if err != nil || len(rows) != 1 {
			b.Fatalf("read %d rows, %v", len(rows), err)
		}
		tx.Discard()
	}
}
