package task_tx

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// TestTxGetPayloadRefs verifies that a transaction declares every reference its
// Task block holds in its own bucket, transform configs included, skips a root
// in another bucket, and declares a root that named the World's own bucket once
// WithoutBucketID cleared it.
func TestTxGetPayloadRefs(t *testing.T) {
	// Name one block for each reference the values carry.
	names := make(map[string]string)
	makeRef := func(name string) *block.BlockRef {
		t.Helper()
		ref, err := block.BuildBlockRef([]byte(name), nil)
		if err != nil {
			t.Fatal(err)
		}
		names[ref.MarshalString()] = name
		return ref
	}
	makeObject := func(name, bucketID string) *bucket.ObjectRef {
		return &bucket.ObjectRef{BucketId: bucketID, RootRef: makeRef(name + "-root"), TransformConfRef: makeRef(name + "-transform")}
	}

	// Carry a block ref, local and foreign bucket refs, and snapshots of an
	// object in the World's own bucket, named world, and in another.
	snapshot := func(name, bucketID string) *forge_value.Value {
		return forge_value.NewValueWithWorldObjectSnapshot(name, &forge_value.WorldObjectSnapshot{Key: name, RootRef: makeObject(name, bucketID)})
	}
	own := snapshot("own", "world")
	inputs := []*forge_value.Value{
		forge_value.NewValueWithBlockRef("context", makeRef("context")),
		forge_value.NewValueWithBucketRef("local", makeObject("local", "")),
		forge_value.NewValueWithBucketRef("remote", makeObject("remote", "other")),
		own,
		snapshot("foreign", "other"),
	}
	for i, input := range inputs {
		inputs[i] = input.WithoutBucketID("world")
	}
	tx := NewTxUpdateInputs("job/task/a0")
	tx.TxUpdateInputs.ValueSet = &forge_target.ValueSet{Inputs: inputs}

	// Require exactly the references of the World's bucket, in order.
	want := []string{
		"context", "local-root", "local-transform", "remote-transform",
		"own-root", "own-transform", "foreign-transform",
	}
	refs := tx.GetPayloadRefs()
	if len(refs) != len(want) {
		t.Fatalf("GetPayloadRefs returned %d refs, want %d", len(refs), len(want))
	}
	for i, ref := range refs {
		if got := names[ref.MarshalString()]; got != want[i] {
			t.Fatalf("payload ref %d is %q, want %q", i, got, want[i])
		}
	}

	// Clearing the ID copied the value, and kept the other bucket's ID.
	if got := own.GetWorldObjectSnapshot().GetRootRef().GetBucketId(); got != "world" {
		t.Fatalf("caller's snapshot bucket = %q, want world", got)
	}
	if got := inputs[4].GetWorldObjectSnapshot().GetRootRef().GetBucketId(); got != "other" {
		t.Fatalf("foreign snapshot bucket = %q, want other", got)
	}
}
