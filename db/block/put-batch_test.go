package block

import "testing"

// TestStoredBlockPutsHeldRefs checks that every way to put a stored block
// again carries its held-only refs beside the refs it asserts. A Volume marks
// the block's list complete from that put, so a ref dropped here loses its
// holder.
func TestStoredBlockPutsHeldRefs(t *testing.T) {
	// Describe a decoded block that names one child and one held-only root.
	var refs [3]*BlockRef
	for i := range refs {
		ref, err := BuildBlockRef([]byte{byte(i)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = ref
	}
	stored := &StoredBlock{Data: []byte{0}, Refs: refs[1:2], HeldRefs: refs[2:], RefsSource: RefsAsserted}

	// Both forms name both, and declare them known.
	entry := stored.PutBatchEntry(refs[0])
	for _, opts := range []*PutOpts{stored.PutOpts(refs[0]), entry.PutOpts()} {
		if !opts.GetRefsKnown() || !opts.GetForceBlockRef().EqualsRef(refs[0]) {
			t.Fatalf("put options %v do not store the block with known refs", opts)
		}
		if len(opts.GetRefs()) != 1 || !opts.GetRefs()[0].EqualsRef(refs[1]) {
			t.Fatalf("put with refs %v, want the child", opts.GetRefs())
		}
		if len(opts.GetHeldRefs()) != 1 || !opts.GetHeldRefs()[0].EqualsRef(refs[2]) {
			t.Fatalf("put with held refs %v, want the held-only root", opts.GetHeldRefs())
		}
	}
}
