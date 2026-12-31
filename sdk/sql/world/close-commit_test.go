package s4wave_sql_world_test

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_sql_world "github.com/s4wave/spacewave/sdk/sql/world"
	"github.com/s4wave/spacewave/sdk/sql/world/sqltest"
	"github.com/s4wave/spacewave/testbed"
)

// closingWorld runs a hook before each World operation reaches the World.
type closingWorld struct {
	world.WorldState
	// before runs before each operation.
	before func()
}

// ApplyWorldOp runs the hook, then applies the operation.
func (w *closingWorld) ApplyWorldOp(ctx context.Context, op world.Operation, sender peer.ID) (uint64, bool, error) {
	w.before()
	return w.WorldState.ApplyWorldOp(ctx, op, sender)
}

// TestCloseDuringCommit checks that a database closed while a commit waits for
// its World operation, as when the committing client disconnects, lets the
// commit finish and refuses later transactions.
func TestCloseDuringCommit(t *testing.T) {
	// Open a database whose World operation closes it.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const objectKey = "sql/close-commit"
	createSqlDbObject(t, ctx, tb.WorldState, objectKey, true)
	ws := &closingWorld{WorldState: tb.WorldState}
	store, closeStore := openWorldBackedSql(t, ctx, ws, objectKey)
	ws.before = closeStore

	// The commit lands although its database closed under it.
	tx := sqltest.OpenTx(t, ctx, store, true, "")
	sqltest.Exec(t, ctx, tx, "CREATE DATABASE alpha")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	reopened, closeReopened := openWorldBackedSql(t, ctx, tb.WorldState, objectKey)
	defer closeReopened()
	sqltest.OpenTx(t, ctx, reopened, false, "/alpha").Discard()

	// The closed database refuses transactions instead of using its old stage.
	for _, write := range []bool{false, true} {
		if tx, err := store.NewSqlTransaction(ctx, write, ""); !errors.Is(err, s4wave_sql_world.ErrClosed) {
			if err == nil {
				tx.Discard()
			}
			t.Fatalf("NewSqlTransaction(write=%v) on a closed database = %v, want ErrClosed", write, err)
		}
	}
}
