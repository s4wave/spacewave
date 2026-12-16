package block

import (
	"testing"

	"github.com/s4wave/spacewave/net/hash"
)

// TestOverflowStageSyncStoresKeptBlocks checks that Sync on an overflow stage
// stores the blocks it kept, children with their parents, and not a block a
// sweep dropped first.
func TestOverflowStageSyncStoresKeptBlocks(t *testing.T) {
	// Open an overflow stage over a pending store that keeps small puts.
	ctx := t.Context()
	inner := newCountStore(hash.HashType_HashType_SHA256)
	ps := NewPendingStore(inner, 1<<20)
	overflow := ps.OpenOverflowStage()
	defer overflow.Release()

	// Build entries of known child lists.
	entry := func(name string, refs ...*BlockRef) *PutBatchEntry {
		t.Helper()
		data := []byte("overflow sync " + name)
		ref, err := BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true}
	}
	child, parent, dropped := entry("child"), entry("parent"), entry("dropped")
	parent.Refs = []*BlockRef{child.Ref}

	// Keep a tree and a block that nothing references.
	if _, err := overflow.PutBlockBatch(ctx, []*PutBatchEntry{child, parent, dropped}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*PutBatchEntry{child, parent, dropped} {
		if exists, err := inner.GetBlockExists(ctx, e.Ref); err != nil || exists {
			t.Fatalf("kept block reached the inner store before Sync: %v, %v", exists, err)
		}
	}

	// Sweep the unreferenced block away, as its writer no longer needs it.
	ps.Sweep([]*BlockRef{parent.Ref}, ps.SweepMark())
	if _, ok := ps.Unflushed(dropped.Ref); ok {
		t.Fatal("the sweep kept an unreferenced block")
	}

	// Sync stores the kept tree under the inner store, and only that.
	if _, err := overflow.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*PutBatchEntry{child, parent} {
		if exists, err := inner.GetBlockExists(ctx, e.Ref); err != nil || !exists {
			t.Fatalf("Sync left a kept block out of the inner store: %v, %v", exists, err)
		}
	}
	if exists, err := inner.GetBlockExists(ctx, dropped.Ref); err != nil || exists {
		t.Fatalf("Sync stored a block a sweep had dropped: %v, %v", exists, err)
	}
	if !overflow.Stored() {
		t.Fatal("the overflow stage does not report the stored blocks")
	}

	// A second Sync stores nothing again.
	batches := func() int {
		inner.mtx.Lock()
		defer inner.mtx.Unlock()
		return inner.batchCalls
	}
	before := batches()
	if _, err := overflow.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got := batches(); got != before {
		t.Fatalf("a second Sync stored again: %d batches before, %d after", before, got)
	}
}
