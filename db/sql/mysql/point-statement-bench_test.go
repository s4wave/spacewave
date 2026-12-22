package mysql

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// cachedTestRoot opens its transactions over a shared decoded-block cache, as a
// World engine does.
type cachedTestRoot struct {
	indexTestRoot
	// cache holds decoded blocks across transactions.
	cache *block.DecodedBlockCache
}

// BuildTransaction opens a transaction that reads through the shared cache.
func (r *cachedTestRoot) BuildTransaction(opts *block.PutOpts) (*block.Transaction, *block.Cursor) {
	tx, cursor := r.indexTestRoot.BuildTransaction(opts)
	tx.SetDecodedBlockCache(r.cache)
	return tx, cursor
}

// BenchmarkPointStatements measures one statement on one row of a table with an
// index, each in a transaction of its own, over an in-memory store.
func BenchmarkPointStatements(b *testing.B) {
	for _, format := range []TableFormat{TableFormat_TABLE_FORMAT_ROW_BLOCKS, TableFormat_TABLE_FORMAT_PAGES} {
		for _, c := range []struct {
			name  string
			query string
			// args returns the arguments of the n-th statement.
			args func(n int64) []driver.NamedValue
		}{
			{"select", "SELECT v FROM a WHERE id = ?", func(n int64) []driver.NamedValue {
				return []driver.NamedValue{{Ordinal: 1, Value: scatteredID(n % benchRows)}}
			}},
			{"update", "UPDATE a SET v = 'changed', k = k + 1 WHERE id = ?", func(n int64) []driver.NamedValue {
				return []driver.NamedValue{{Ordinal: 1, Value: scatteredID(n % benchRows)}}
			}},
			{"insert", "INSERT INTO a VALUES (?, 7, 'inserted')", func(n int64) []driver.NamedValue {
				return []driver.NamedValue{{Ordinal: 1, Value: scatteredID(benchRows + n)}}
			}},
		} {
			b.Run(format.String()+"/"+c.name, func(b *testing.B) {
				benchPointStatement(b, format, c.query, c.args, c.name != "select")
			})
		}
	}
}

// benchRows is the number of rows BenchmarkPointStatements starts with.
const benchRows = 5000

// scatteredID returns the key insertScattered gives row n.
func scatteredID(n int64) int64 {
	return int64(uint32(n) * 2654435761) //nolint:gosec // the wrap spreads the keys
}

// benchPointStatement loads the table and runs query once per iteration.
func benchPointStatement(b *testing.B, format TableFormat, query string, args func(n int64) []driver.NamedValue, write bool) {
	// Load the table in one transaction.
	ctx := b.Context()
	root := &cachedTestRoot{indexTestRoot: indexTestRoot{store: block_mock.NewMockStore(0)}, cache: block.NewDecodedBlockCache()}
	engine := NewEngine()
	defer engine.Close()
	database := NewMysql(root, nil, WithEngine(engine), WithTableFormat(format))
	run := func(ctx context.Context, write bool, statements func(conn SqlConn) error) {
		// Run the statements on a connection, and commit what a write changed.
		tx, err := database.NewMysqlTransaction(ctx, write)
		if err != nil {
			b.Fatal(err)
		}
		defer tx.Discard()
		if _, err := tx.OpenDatabase(ctx, "probe", write); err != nil {
			b.Fatal(err)
		}
		conn, err := NewSqlConn(ctx, tx, "/probe")
		if err != nil {
			b.Fatal(err)
		}
		if err := statements(conn); err != nil {
			b.Fatal(err)
		}
		if write {
			if err := tx.Commit(ctx); err != nil {
				b.Fatal(err)
			}
		}
	}
	run(ctx, true, func(conn SqlConn) error {
		if _, err := conn.ExecContext(ctx, "CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64), KEY by_k (k))", nil); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, insertScattered(0, benchRows), nil)
		return err
	})

	// Run the statement in a transaction of its own each time.
	b.ReportAllocs()
	var n int64
	for b.Loop() {
		run(ctx, write, func(conn SqlConn) error {
			// A write returns no row. A select reads its one row.
			if write {
				_, err := conn.ExecContext(ctx, query, args(n))
				return err
			}
			rows, err := conn.QueryContext(ctx, query, args(n))
			if err != nil {
				return err
			}
			if err := rows.Next(make([]driver.Value, 1)); err != nil {
				return err
			}
			return rows.Close()
		})
		n++
	}
}
