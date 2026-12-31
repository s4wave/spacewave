package mysql

import (
	"testing"

	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/tx"
)

// TestCommitReportsDiscardedTransaction checks that Commit of a finished write
// transaction fails instead of reporting success for staged data it dropped.
func TestCommitReportsDiscardedTransaction(t *testing.T) {
	// Commit one database, then a transaction that stages another and drops it.
	ctx := t.Context()
	var commits int
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, func(*bucket.ObjectRef) error {
		commits++
		return nil
	})
	runMysqlTx(t, ctx, database, true, "CREATE TABLE kept (id BIGINT PRIMARY KEY)")
	discarded, err := database.NewMysqlTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := discarded.OpenDatabase(ctx, "staged", true); err != nil {
		t.Fatal(err)
	}
	discarded.Discard()

	// Its commit fails and the staged database stays unseen.
	if err := discarded.Commit(ctx); err != tx.ErrDiscarded {
		t.Fatalf("Commit after Discard = %v, want %v", err, tx.ErrDiscarded)
	}
	reader, err := database.NewMysqlTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Discard()
	if n := reader.DatabaseCount(); n != 1 || commits != 1 {
		t.Fatalf("%d databases after %d commits, want one of each", n, commits)
	}
}
