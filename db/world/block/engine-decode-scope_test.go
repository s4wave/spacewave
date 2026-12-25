package world_block_test

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// TestEngineSharesDecodedBlocks checks that an engine opened on a cursor
// without a decoded-block scope shares decoded blocks between its read
// transactions, so a second one reads no block the first one decoded.
func TestEngineSharesDecodedBlocks(t *testing.T) {
	// Open an engine on a plain cursor and write one object.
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
	eng, err := world_block.NewEngine(ctx, le, ocs, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	key := writeBenchObjects(ctx, t, eng, 1)[0]

	// Read the object's body in a transaction of its own, counting blocks read.
	read := func() uint64 {
		readCtx, counter := block.WithReadCounter(ctx)
		tx, err := eng.NewTransaction(readCtx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		_, _, err = world.AccessWorldObject(readCtx, tx, key, false, func(cursor *block.Cursor) error {
			_, err := block_mock.UnmarshalExample(readCtx, cursor)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return counter.Snapshot().BlockReadCount
	}

	// The first read warms the scope for the second.
	read()
	if n := read(); n != 0 {
		t.Fatalf("the second read transaction read %d blocks again", n)
	}
}
