package forge_target

import (
	"bytes"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/sbset"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world/refwalk"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/hash"
)

// TestValidateRejectsDuplicateInputNames checks that a Target with two inputs
// of the same name fails validation.
func TestValidateRejectsDuplicateInputNames(t *testing.T) {
	tgt := &Target{Inputs: []*Input{{Name: "src"}, {Name: "src"}}}
	if err := tgt.Validate(); !errors.Is(err, sbset.ErrNonUniqueName) {
		t.Fatalf("Validate() = %v, want %v", err, sbset.ErrNonUniqueName)
	}
}

// TestTargetExtractBlockRefsMatchesScan checks that ExtractBlockRefs finds
// every same-bucket hash that refwalk.ScanHits finds in a marshaled Target.
func TestTargetExtractBlockRefsMatchesScan(t *testing.T) {
	// Build a Target with refs in Input and Output inline Values.
	refOf := func(b byte) *block.BlockRef {
		return &block.BlockRef{Hash: &hash.Hash{
			HashType: hash.HashType_HashType_SHA256,
			Hash:     bytes.Repeat([]byte{b}, 32),
		}}
	}
	tgt := &Target{
		Inputs: []*Input{
			{
				Name:      "in-block",
				InputType: InputType_InputType_VALUE,
				Value:     forge_value.NewValueWithBlockRef("in-block", refOf(1)),
			},
			{
				Name:      "in-bucket",
				InputType: InputType_InputType_VALUE,
				Value: forge_value.NewValueWithBucketRef("in-bucket", &bucket.ObjectRef{
					RootRef:          refOf(2),
					TransformConfRef: refOf(3),
				}),
			},
			{
				Name:      "in-snap",
				InputType: InputType_InputType_VALUE,
				Value: forge_value.NewValueWithWorldObjectSnapshot("in-snap", &forge_value.WorldObjectSnapshot{
					Key:     "obj",
					RootRef: &bucket.ObjectRef{RootRef: refOf(4)},
				}),
			},
		},
		Outputs: []*Output{
			{
				Name:       "out-block",
				OutputType: OutputType_OutputType_VALUE,
				Value:      forge_value.NewValueWithBlockRef("out-block", refOf(5)),
			},
			{
				Name:       "out-bucket",
				OutputType: OutputType_OutputType_VALUE,
				Value:      forge_value.NewValueWithBucketRef("out-bucket", &bucket.ObjectRef{RootRef: refOf(6)}),
			},
		},
	}

	// Compare typed extraction with the wire-level hash scan.
	raw, err := tgt.MarshalVT()
	if err != nil {
		t.Fatalf("MarshalVT() = %v", err)
	}
	hits, ok := refwalk.ScanHits(raw)
	if !ok {
		t.Fatal("ScanHits() returned ok=false")
	}
	refs, err := block.ExtractBlockRefs(tgt)
	if err != nil {
		t.Fatalf("ExtractBlockRefs() = %v", err)
	}
	extracted := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		extracted[ref.MarshalString()] = struct{}{}
	}
	for _, hit := range hits {
		if _, found := extracted[hit.Ref.MarshalString()]; !found {
			t.Errorf("ExtractBlockRefs omitted scanned hash at field %s (%s)", hit.Path, hit.Ref.MarshalString())
		}
	}
	if len(extracted) != 6 {
		t.Fatalf("ExtractBlockRefs found %d unique refs, want 6", len(extracted))
	}
}
