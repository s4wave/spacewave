package world_block

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// TestReadOnlyTxSharesPublishedRootBlock verifies that concurrent read-only
// transactions share the published immutable World root without deep-cloning
// it, while a write transaction receives its own private clone.
func TestReadOnlyTxSharesPublishedRootBlock(t *testing.T) {
	// Open a testbed Engine and commit one object so a published head exists.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	ocs, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ocs.Release()
	eng, err := NewEngine(ctx, le, ocs, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	wtx, err := eng.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	obj, _, err := world.CreateWorldObject(ctx, wtx, "shared/root/item", func(cursor *block.Cursor) error {
		cursor.SetBlock(block_mock.NewExample("initial"), true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(obj)
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Open two read-only transactions and verify both share the published root pointer.
	rtx1, err := eng.NewBlockEngineTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx1.Discard()
	rtx2, err := eng.NewBlockEngineTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx2.Discard()
	r1, err := rtx1.readTx.Load().state.GetRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := rtx2.readTx.Load().state.GetRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r1 != r2 {
		t.Fatalf("read-only transactions received distinct World roots %p and %p, want shared root", r1, r2)
	}

	// Open a write transaction and verify it receives an isolated clone.
	wtx2, err := eng.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer wtx2.Discard()
	wr, err := wtx2.writeTx.state.GetRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if wr == r1 {
		t.Fatalf("write transaction shared published World root %p with read-only transaction", wr)
	}
}
