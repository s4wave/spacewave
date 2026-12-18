package world_block_tx_test

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	"github.com/sirupsen/logrus"
)

// errTxLookup is a read failure of the World under a transaction.
var errTxLookup = errors.New("tx lookup failure")

// lookupFailWorld is a WorldState whose object lookups fail to read.
type lookupFailWorld struct {
	world.WorldState
}

// GetObject fails as a storage read does.
func (lookupFailWorld) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	return nil, false, errTxLookup
}

// TestTransactionRefusals pins that each transaction type refuses what it and
// the World decide as a *world.OpRefusedError, and leaves a failed read as a
// plain error.
func TestTransactionRefusals(t *testing.T) {
	// Start a testbed and open an empty root cursor.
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

	// Build a writable World holding one object.
	ws, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}
	created, err := world_block.BuildMockObject(ctx, ws, "present")
	world.ReleaseObjectState(created)
	if err != nil {
		t.Fatal(err)
	}

	// Describe the transactions that cannot apply to this World.
	cases := []struct {
		name string
		tx   world_block_tx.Transaction
	}{
		{"create empty key", &world_block_tx.TxCreateObject{RootRef: &bucket.ObjectRef{}}},
		{"create existing", &world_block_tx.TxCreateObject{ObjectKey: "present"}},
		{"delete empty key", &world_block_tx.TxDeleteObject{}},
		{"delete missing", &world_block_tx.TxDeleteObject{ObjectKey: "missing", FailIfNotFound: true}},
		{"inc rev empty key", &world_block_tx.TxObjectIncRev{}},
		{"inc rev missing", &world_block_tx.TxObjectIncRev{ObjectKey: "missing"}},
		{"set empty key", &world_block_tx.TxObjectSet{}},
		{"set missing", &world_block_tx.TxObjectSet{ObjectKey: "missing"}},
		{"rename empty key", &world_block_tx.TxRenameObject{OldObjectKey: "present"}},
		{"rename missing", &world_block_tx.TxRenameObject{OldObjectKey: "missing", NewObjectKey: "next"}},
		{"set quad empty", &world_block_tx.TxSetGraphQuad{}},
		{"apply world op empty type", &world_block_tx.TxApplyWorldOp{}},
		{"apply object op empty type", &world_block_tx.TxApplyObjectOp{ObjectKey: "present"}},
		{"apply object op empty key", &world_block_tx.TxApplyObjectOp{OperationTypeId: "op"}},
	}
	for _, c := range cases {
		_, err := c.tx.ExecuteTx(ctx, "", nil, ws)
		if !world.IsOpRefusedError(err) {
			t.Errorf("%s: err = %v, want *world.OpRefusedError", c.name, err)
		}
	}

	// A failed lookup of the target object is not a refusal.
	failing := lookupFailWorld{ws}
	for _, tx := range []world_block_tx.Transaction{
		&world_block_tx.TxDeleteObject{ObjectKey: "present", FailIfNotFound: true},
		&world_block_tx.TxObjectIncRev{ObjectKey: "present"},
		&world_block_tx.TxObjectSet{ObjectKey: "present"},
	} {
		_, err := tx.ExecuteTx(ctx, "", nil, failing)
		if !errors.Is(err, errTxLookup) || world.IsOpRefusedError(err) {
			t.Errorf("%T lookup failure: err = %v, want the untyped read failure", tx, err)
		}
	}
}
