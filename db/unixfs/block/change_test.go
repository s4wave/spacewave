package unixfs_block

import (
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// TestFSChangeEdges checks that an FSObject lists the refs of its last change
// sub-block as graph edges and that each FSChange id maps back.
func TestFSChangeEdges(t *testing.T) {
	// Build refs for the previous change, transaction and two values.
	var refs []*block.BlockRef
	for _, name := range []string{"prev", "tx", "value0", "value1"} {
		ref, err := block.BuildBlockRef([]byte(name), nil)
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	change := &FSChange{PrevRef: refs[0], TransactionRef: refs[1], ValueRef: []*block.BlockRef{refs[2], refs[3]}}

	// Extract the edges a put of the FSObject would record.
	got, err := block.ExtractBlockRefs(&FSObject{LastChange: change})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(got, refs, (*block.BlockRef).EqualsRef) {
		t.Fatalf("fs object edges = %v, want %v", got, refs)
	}

	// Apply every change edge to a change with empty value slots.
	edges, err := change.GetBlockRefs()
	if err != nil {
		t.Fatal(err)
	}
	dst := &FSChange{ValueRef: make([]*block.BlockRef, 2)}
	for id, ref := range edges {
		if err := dst.ApplyBlockRef(id, ref); err != nil {
			t.Fatal(err)
		}
	}
	got, err = block.ExtractBlockRefs(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(got, refs, (*block.BlockRef).EqualsRef) {
		t.Fatalf("applied change edges = %v, want %v", got, refs)
	}

	// Expect an empty change to list no edges.
	got, err = block.ExtractBlockRefs(&FSObject{LastChange: &FSChange{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("empty change edges = %v", got)
	}
}
