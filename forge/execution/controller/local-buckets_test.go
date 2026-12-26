package execution_controller

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// TestWithoutLocalBuckets checks that a reference into the World's own bucket
// compares equal with and without the bucket's ID, as the Task that stored an
// input and the Execution that resolves it again write it, and that a reference
// to another bucket does not.
func TestWithoutLocalBuckets(t *testing.T) {
	// Name one root in no bucket, the World's and another.
	root, err := block.BuildBlockRef([]byte("root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	inBucket := func(bucketID string) []*forge_value.Value {
		return []*forge_value.Value{
			forge_value.NewValueWithBucketRef("input", &bucket.ObjectRef{RootRef: root, BucketId: bucketID}),
		}
	}
	stored := withoutLocalBuckets(inBucket(""), "world")

	// Compare what each resolves to with what the Task stored.
	for bucketID, equal := range map[string]bool{"": true, "world": true, "other": false} {
		resolved := inBucket(bucketID)
		added, removed, changed := stored.Compare(withoutLocalBuckets(resolved, "world"))
		if same := len(added)+len(removed)+len(changed) == 0; same != equal {
			t.Errorf("bucket %q compares equal = %v, want %v", bucketID, same, equal)
		}
		if got := resolved[0].GetBucketRef().GetBucketId(); got != bucketID {
			t.Errorf("the resolved input changed its bucket from %q to %q", bucketID, got)
		}
	}
}
