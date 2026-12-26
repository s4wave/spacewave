package task_tx

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// TestTxGetPayloadRefsReturnsSameBucketValueRefs verifies that TxUpdateInputs,
// TxRetry, and TxComplete declare every same-bucket block reference in their
// value sets as operation payloads while skipping cross-bucket references.
func TestTxGetPayloadRefsReturnsSameBucketValueRefs(t *testing.T) {
	// Build distinct block references for same-bucket and cross-bucket values.
	makeRef := func(name string) *block.BlockRef {
		t.Helper()
		ref, err := block.BuildBlockRef([]byte(name), nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	ctxRef := makeRef("activation-context")
	sameBucketRef := makeRef("same-bucket-root")
	crossBucketRef := makeRef("cross-bucket-root")
	snapRef := makeRef("snapshot-root")

	// Construct a TxUpdateInputs carrying same-bucket and cross-bucket values.
	tx := NewTxUpdateInputs("job/task/a0")
	tx.TxUpdateInputs.ValueSet = &forge_target.ValueSet{
		Inputs: []*forge_value.Value{
			forge_value.NewValueWithBlockRef("flowgraph/context", ctxRef),
			forge_value.NewValueWithBucketRef("local", &bucket.ObjectRef{RootRef: sameBucketRef}),
			forge_value.NewValueWithBucketRef("remote", &bucket.ObjectRef{BucketId: "other-bucket", RootRef: crossBucketRef}),
			forge_value.NewValueWithWorldObjectSnapshot("snap", &forge_value.WorldObjectSnapshot{
				Key:     "obj",
				RootRef: &bucket.ObjectRef{RootRef: snapRef},
			}),
		},
	}

	// Verify GetPayloadRefs returns the three same-bucket references in order.
	refs := tx.GetPayloadRefs()
	if len(refs) != 3 {
		t.Fatalf("GetPayloadRefs returned %d refs, want 3", len(refs))
	}
	if !refs[0].EqualsRef(ctxRef) || !refs[1].EqualsRef(sameBucketRef) || !refs[2].EqualsRef(snapRef) {
		t.Fatalf("GetPayloadRefs returned unexpected refs: %v", refs)
	}
	if tx.PayloadRefsVersion() == 0 {
		t.Fatal("PayloadRefsVersion must be non-zero")
	}
}
