package world_block_tx

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/net/hash"
)

// TestTxBatchAcceptsOpWithoutFields checks that a batch holding an operation
// with a type and an empty body replays, and that one naming no type is
// refused, as a commit does with each.
func TestTxBatchAcceptsOpWithoutFields(t *testing.T) {
	// batch marshals and reads back a batch, as a replay reads it.
	batch := func(typeID string) *TxBatch {
		t.Helper()
		tx := &Tx{TxType: TxType_TxType_APPLY_WORLD_OP, TxApplyWorldOp: &TxApplyWorldOp{OperationTypeId: typeID}}
		data, err := (&TxBatch{Txs: []*Tx{tx}}).MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		read := &TxBatch{}
		if err := read.UnmarshalVT(data); err != nil {
			t.Fatal(err)
		}
		return read
	}

	// Only the operation without a type is empty.
	if op := batch("test/no-fields"); op.GetEmpty() || op.Validate() != nil {
		t.Fatalf("an operation without fields is refused: %v", op.Validate())
	}
	if op := batch(""); !op.GetEmpty() || op.Validate() == nil {
		t.Fatal("an operation without a type is accepted")
	}
}

// TestTxBatchClearBucketID checks that a replicated batch references object
// roots in the writer's bucket without its bucket ID, and keeps foreign
// buckets.
func TestTxBatchClearBucketID(t *testing.T) {
	// Build roots in the writer's bucket and in a foreign bucket.
	h, err := hash.Sum(hash.HashType_HashType_SHA256, []byte("device"))
	if err != nil {
		t.Fatal(err.Error())
	}
	rootRef := block.NewBlockRef(h)
	local := &bucket.ObjectRef{RootRef: rootRef, BucketId: "writer"}
	foreign := &bucket.ObjectRef{RootRef: rootRef, BucketId: "other"}

	// Record a create and a set at the top level and in a nested batch.
	create, _ := NewTxCreateObject("a", local)
	set, _ := NewTxObjectSet("b", foreign, local)
	nested, _ := NewTxObjectSet("c", local, foreign)
	batch := &TxBatch{Txs: []*Tx{create, set, {TxType: TxType_TxType_BATCH, TxBatch: &TxBatch{Txs: []*Tx{nested}}}}}
	batch.ClearBucketID("writer")

	// Only roots in the writer's bucket lose their bucket ID.
	if got := create.GetTxCreateObject().GetRootRef().GetBucketId(); got != "" {
		t.Fatalf("create bucket = %q, want empty", got)
	}
	if got := set.GetTxObjectSet().GetRootRef().GetBucketId(); got != "other" {
		t.Fatalf("foreign set bucket = %q, want other", got)
	}
	if got := nested.GetTxObjectSet().GetRootRef().GetBucketId(); got != "" {
		t.Fatalf("nested set bucket = %q, want empty", got)
	}

	// Expected roots use the same participant-independent spelling, and
	// cloning the transaction retains its expectation without aliasing it.
	if set.GetTxObjectSet().GetExpectedRootRef().GetBucketId() != "" || nested.GetTxObjectSet().GetExpectedRootRef().GetBucketId() != "other" {
		t.Fatal("expected roots were not localized with replacement roots")
	}
	cloned := batch.Clone()
	if !cloned.GetTxs()[1].GetTxObjectSet().GetExpectedRootRef().EqualsRef(set.GetTxObjectSet().GetExpectedRootRef()) {
		t.Fatal("clone dropped the expected root")
	}
	cloned.GetTxs()[1].TxObjectSet.ExpectedRootRef.BucketId = "changed"
	if set.GetTxObjectSet().GetExpectedRootRef().GetBucketId() != "" {
		t.Fatal("clone aliases the expected root")
	}

	// The caller's ref is unchanged.
	if local.GetBucketId() != "writer" {
		t.Fatalf("caller ref bucket = %q, want writer", local.GetBucketId())
	}
}
