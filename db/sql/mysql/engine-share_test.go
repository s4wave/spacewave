package mysql

import (
	"database/sql/driver"
	"fmt"
	"io"
	"strconv"
	"testing"

	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"golang.org/x/sync/errgroup"
)

// TestHandlesShareEngine runs transactions of many short-lived handles at once
// on one engine. Each handle closes after its transaction, and each statement
// reads and writes only its own store.
func TestHandlesShareEngine(t *testing.T) {
	engine := NewEngine()
	var group errgroup.Group
	for worker := range 8 {
		group.Go(func() error {
			// Every worker's store holds the same table with its own rows.
			ctx := t.Context()
			root := &indexTestRoot{store: block_mock.NewMockStore(0)}
			for round := range 20 {
				database := NewMysql(root, nil, WithEngine(engine), WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
				got, err := addAndSum(t, database, round == 0, worker+1)
				if err != nil {
					return err
				}
				if want := (round + 1) * (worker + 1); got != want {
					return fmt.Errorf("worker %d sums to %d after round %d, want %d", worker, got, round, want)
				}
				if err := database.Close(); err != nil {
					return err
				}
			}
			return ctx.Err()
		})
	}
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}

	// The handles left the engine open.
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithEngine(engine))
	if got, err := addAndSum(t, database, true, 3); err != nil || got != 3 {
		t.Fatalf("sum after the handles closed is %d: %v", got, err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
}

// addAndSum inserts v in table a, created first when create is set, and
// returns the sum of the table's values read in the same transaction.
func addAndSum(t *testing.T, database *Mysql, create bool, v int) (int, error) {
	// Open a connection on a write transaction.
	ctx := t.Context()
	tx, err := database.NewMysqlTransaction(ctx, true)
	if err != nil {
		return 0, err
	}
	defer tx.Discard()
	if _, err := tx.OpenDatabase(ctx, "app", true); err != nil {
		return 0, err
	}
	conn, err := NewSqlConn(ctx, tx, "/app")
	if err != nil {
		return 0, err
	}

	// Insert the value.
	if create {
		if _, err := conn.ExecContext(ctx, "CREATE TABLE a (id BIGINT PRIMARY KEY AUTO_INCREMENT, v BIGINT)", nil); err != nil {
			return 0, err
		}
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO a (v) VALUES (?)", []driver.NamedValue{{Ordinal: 1, Value: int64(v)}}); err != nil {
		return 0, err
	}

	// Sum the values, then commit.
	rows, err := conn.QueryContext(ctx, "SELECT CAST(SUM(v) AS CHAR) FROM a", nil)
	if err != nil {
		return 0, err
	}
	row := make([]driver.Value, 1)
	if err := rows.Next(row); err != nil {
		return 0, err
	}
	if err := rows.Next(make([]driver.Value, 1)); err != io.EOF {
		return 0, fmt.Errorf("read a second sum: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	sum, err := strconv.Atoi(fmt.Sprint(row[0]))
	if err != nil {
		return 0, err
	}
	return sum, tx.Commit(ctx)
}
