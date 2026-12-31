package s4wave_sql_world_test

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/sdk/sql/world/sqltest"
	"github.com/s4wave/spacewave/testbed"
)

// TestCommitDiscardedTransaction checks that committing a discarded transaction
// fails for its caller alone: the staged data stays unseen and the database
// keeps serving the other clients.
func TestCommitDiscardedTransaction(t *testing.T) {
	// Open a database and discard a transaction that staged a change.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const objectKey = "sql/commit-discarded"
	createSqlDbObject(t, ctx, tb.WorldState, objectKey, true)
	store, closeStore := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeStore()
	discarded := sqltest.OpenTx(t, ctx, store, true, "")
	sqltest.Exec(t, ctx, discarded, "CREATE DATABASE staged")
	discarded.Discard()

	// Its commit fails.
	if err := discarded.Commit(ctx); !errors.Is(err, tx.ErrDiscarded) {
		t.Errorf("Commit after Discard = %v, want %v", err, tx.ErrDiscarded)
	}

	// Another client writes and reads without the staged database.
	writer := sqltest.OpenTx(t, ctx, store, true, "")
	sqltest.Exec(t, ctx, writer, "CREATE DATABASE kept")
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	expectDatabases(t, ctx, store, "kept")
}
