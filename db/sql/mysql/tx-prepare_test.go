package mysql

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestPreparedCommit prepares a write without storing it, commits it with and
// without another write in between, and compares it with the same write
// committed directly.
func TestPreparedCommit(t *testing.T) {
	// Begin two stores with the same rows.
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	root := &indexTestRoot{store: store}
	database := NewMysql(root, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	runMysqlTx(t, ctx, database, true,
		"CREATE TABLE a (id BIGINT PRIMARY KEY, k BIGINT, v VARCHAR(64), KEY by_k (k))", insertScattered(0, 5000))
	before := rootRef(t, database)
	direct := NewMysql(&indexTestRoot{store: store, ref: before}, nil)
	prepare := func(statement string) *PreparedCommit {
		// Run the statement and prepare its commit.
		tx, err := database.NewMysqlTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if _, err := tx.OpenDatabase(ctx, "probe", false); err != nil {
			t.Fatal(err)
		}
		conn, err := NewSqlConn(ctx, tx, "/probe")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, statement, nil); err != nil {
			t.Fatal(err)
		}
		prepared, err := tx.Prepare(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return prepared
	}
	commit := func(prepared *PreparedCommit, want bool) *block.BlockRef {
		// Commit it and return the store's root.
		if got, err := database.CommitPrepared(ctx, prepared); err != nil || got != want {
			t.Fatalf("committed = %v, %v; want %v", got, err, want)
		}
		return rootRef(t, database)
	}

	// Preparing leaves no block and no root behind.
	const statement = "UPDATE a SET k = k + 7, v = 'moved' WHERE k IN (3, 1500, 4000)"
	prepared := prepare(statement)
	if len(prepared.blocks) == 0 {
		t.Fatal("the prepared commit has no blocks")
	}
	for _, entry := range prepared.blocks {
		if found, err := store.GetBlockExists(ctx, entry.Ref); err != nil || found {
			t.Fatalf("preparing stored block %s: %v", entry.Ref.MarshalString(), err)
		}
	}
	if after := rootRef(t, database); !after.EqualsRef(before) {
		t.Fatal("preparing moved the root")
	}

	// Committing it has the result of the direct write.
	runMysqlTx(t, ctx, direct, true, statement)
	if got, want := commit(prepared, true), rootRef(t, direct); !got.EqualsRef(want) {
		t.Fatalf("the prepared commit's root is %s; want %s", got.MarshalString(), want.MarshalString())
	}

	// A caller that tries again from the same root commits it again.
	root.ref = before
	commit(prepared, true)

	// A commit prepared before another write changes nothing.
	stale := prepare("UPDATE a SET v = 'stale' WHERE k = 10")
	runMysqlTx(t, ctx, database, true, "DELETE FROM a WHERE k = 20")
	newest := rootRef(t, database)
	if got := commit(stale, false); !got.EqualsRef(newest) {
		t.Fatal("a stale prepared commit moved the root")
	}
}
