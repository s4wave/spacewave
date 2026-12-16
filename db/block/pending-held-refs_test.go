package block

import (
	"slices"
	"testing"

	"github.com/s4wave/spacewave/net/hash"
)

// heldRefsFixture is a kept tree whose root names a child as a walker ref and
// a block in another bucket as a held-only ref.
type heldRefsFixture struct {
	// store keeps the tree over a count store that holds none of it.
	store *PendingStore
	// root, child and plain are the kept entries.
	root, child, plain *PutBatchEntry
	// foreign is the held-only target, which no store here holds.
	foreign *BlockRef
}

// newHeldRefsFixture keeps a root with a ref and a held ref, its child, and a
// leaf with neither.
func newHeldRefsFixture(t *testing.T) *heldRefsFixture {
	t.Helper()

	// Build keepable entries from a name and their ref lists.
	entry := func(name string, refs, held []*BlockRef) *PutBatchEntry {
		data := []byte("held refs " + name)
		ref, err := BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &PutBatchEntry{Ref: ref, Data: data, Refs: refs, HeldRefs: held, RefsKnown: true}
	}

	// Name a root that lists a child and a held target no store here holds.
	foreignRef, err := BuildBlockRef([]byte("held refs foreign"), nil)
	if err != nil {
		t.Fatal(err)
	}
	child := entry("child", nil, nil)
	root := entry("root", []*BlockRef{child.Ref}, []*BlockRef{foreignRef})
	plain := entry("plain", nil, nil)

	// Keep all three, children first.
	ps := NewPendingStore(newCountStore(hash.HashType_HashType_SHA256), 1<<20)
	if _, err := ps.PutBlockBatch(t.Context(), []*PutBatchEntry{child, root, plain}); err != nil {
		t.Fatal(err)
	}
	return &heldRefsFixture{store: ps, root: root, child: child, plain: plain, foreign: foreignRef}
}

// requireRefs fails the test unless got names the same refs as want in order.
func requireRefs(t *testing.T, what string, got, want []*BlockRef) {
	t.Helper()
	if !slices.EqualFunc(got, want, func(a, b *BlockRef) bool { return a.EqualsRef(b) }) {
		t.Fatalf("%s = %v; want %v", what, got, want)
	}
}

// requireKeptIntact fails the test unless the kept root still lists exactly
// the refs it was put with, so a read did not change the store's slices.
func (f *heldRefsFixture) requireKeptIntact(t *testing.T) {
	t.Helper()

	// Read the kept root's own slices.
	e := f.store.lookup(f.root.Ref)
	if e == nil {
		t.Fatal("the kept root is gone")
	}
	requireRefs(t, "kept refs", e.Refs, []*BlockRef{f.child.Ref})
	requireRefs(t, "kept held refs", e.HeldRefs, []*BlockRef{f.foreign})
}

// TestPendingStoreGetStoredBlockKeepsHeldRefs checks that a kept block reads
// back with its walker refs and its held-only refs apart.
func TestPendingStoreGetStoredBlockKeepsHeldRefs(t *testing.T) {
	// Read the kept root, a kept block with no held refs, and a block no store holds.
	ctx := t.Context()
	f := newHeldRefsFixture(t)
	stored, err := f.store.GetStoredBlock(ctx, f.root.Ref)
	if err != nil || stored == nil {
		t.Fatalf("read the kept root: %v, %v", stored, err)
	}

	// The held ref is not a walker ref, and the walker ref is not a held ref.
	requireRefs(t, "Refs", stored.Refs, []*BlockRef{f.child.Ref})
	requireRefs(t, "HeldRefs", stored.HeldRefs, []*BlockRef{f.foreign})
	requireRefs(t, "GetHeldRefs", stored.GetHeldRefs(), []*BlockRef{f.foreign})
	if !stored.RefsSource.Asserted() {
		t.Fatalf("RefsSource = %v; want asserted", stored.RefsSource)
	}
	plain, err := f.store.GetStoredBlock(ctx, f.plain.Ref)
	if err != nil || plain == nil || len(plain.Refs) != 0 || len(plain.HeldRefs) != 0 {
		t.Fatalf("read a kept block with no refs: %v, %v", plain, err)
	}

	// The read left the kept block as it was.
	f.requireKeptIntact(t)
}

// TestPendingStoreGetStoredBlockBatchKeepsHeldRefs checks the batch read of
// kept blocks gives each its own refs and held refs.
func TestPendingStoreGetStoredBlockBatchKeepsHeldRefs(t *testing.T) {
	// Read the kept blocks and an absent one in one batch.
	ctx := t.Context()
	f := newHeldRefsFixture(t)
	refs := []*BlockRef{f.plain.Ref, f.root.Ref, f.child.Ref}
	got := make([]*StoredBlock, len(refs))
	err := f.store.GetStoredBlockBatch(ctx, refs, func(i int, stored *StoredBlock, err error) error {
		if err != nil {
			return err
		}
		got[i] = stored
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Only the root has held refs, and they stay out of Refs.
	for i, stored := range got {
		if stored == nil {
			t.Fatalf("block %d missing from the batch", i)
		}
	}
	requireRefs(t, "root Refs", got[1].Refs, []*BlockRef{f.child.Ref})
	requireRefs(t, "root HeldRefs", got[1].HeldRefs, []*BlockRef{f.foreign})
	for _, i := range []int{0, 2} {
		if len(got[i].Refs) != 0 || len(got[i].HeldRefs) != 0 {
			t.Fatalf("block %d has refs %v held %v; want none", i, got[i].Refs, got[i].HeldRefs)
		}
	}
	f.requireKeptIntact(t)
}

// TestCopyGraphKeepsHeldRefs checks that a graph copy from a PendingStore
// writes each block with its held-only refs, follows only the walker refs, and
// so never reads the held target.
func TestCopyGraphKeepsHeldRefs(t *testing.T) {
	// Copy the kept tree into a second pending store.
	ctx := t.Context()
	f := newHeldRefsFixture(t)
	dst := NewPendingStore(newCountStore(hash.HashType_HashType_SHA256), 1<<20)
	if err := CopyGraph(ctx, f.store, dst, f.root.Ref, nil); err != nil {
		t.Fatalf("copy the kept tree: %v", err)
	}

	// The copied root has the same refs and held refs.
	copied, err := dst.GetStoredBlock(ctx, f.root.Ref)
	if err != nil || copied == nil {
		t.Fatalf("read the copied root: %v, %v", copied, err)
	}
	requireRefs(t, "copied Refs", copied.Refs, []*BlockRef{f.child.Ref})
	requireRefs(t, "copied HeldRefs", copied.HeldRefs, []*BlockRef{f.foreign})

	// The held target was neither followed nor copied, and the child was.
	if ok, err := dst.GetBlockExists(ctx, f.foreign); err != nil || ok {
		t.Fatalf("the copy reached the held target: %v, %v", ok, err)
	}
	if ok, err := dst.GetBlockExists(ctx, f.child.Ref); err != nil || !ok {
		t.Fatalf("the copy missed the child: %v, %v", ok, err)
	}
	f.requireKeptIntact(t)
}

// TestPendingStoreUnflushedKeepsHeldRefs checks Unflushed lists the held-only
// refs apart from the child refs a page walk follows.
func TestPendingStoreUnflushedKeepsHeldRefs(t *testing.T) {
	// Read the kept root before any flush stored it.
	f := newHeldRefsFixture(t)
	got, ok := f.store.Unflushed(f.root.Ref)
	if !ok {
		t.Fatal("the kept root is not unflushed")
	}

	// Refs keep the walker children only and HeldRefs the held-only ones.
	requireRefs(t, "Unflushed Refs", got.Refs, []*BlockRef{f.child.Ref})
	requireRefs(t, "Unflushed HeldRefs", got.HeldRefs, []*BlockRef{f.foreign})
	f.requireKeptIntact(t)
}

// TestBufferedStoreGetStoredBlockKeepsHeldRefs checks a block pending in a
// BufferedStore reads back with its held-only refs, as a copy of it needs, and
// that the read hands out copies.
func TestBufferedStoreGetStoredBlockKeepsHeldRefs(t *testing.T) {
	// Buffer a block with a held ref.
	ctx := t.Context()
	store := NewBufferedStore(ctx, newCountStore(hash.HashType_HashType_SHA256))
	child, err := BuildBlockRef([]byte("buffered child"), nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := BuildBlockRef([]byte("buffered foreign"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ref, _, err := store.PutBlock(ctx, []byte("buffered held"), &PutOpts{Refs: []*BlockRef{child}, HeldRefs: []*BlockRef{foreign}, RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}

	// Read it back, then change the answer.
	stored, err := store.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil {
		t.Fatalf("read the buffered block: %v, %v", stored, err)
	}
	requireRefs(t, "Refs", stored.Refs, []*BlockRef{child})
	requireRefs(t, "HeldRefs", stored.HeldRefs, []*BlockRef{foreign})
	stored.HeldRefs[0] = nil

	// The buffered block kept its held refs.
	again, err := store.GetStoredBlock(ctx, ref)
	if err != nil || again == nil {
		t.Fatalf("read the buffered block again: %v, %v", again, err)
	}
	requireRefs(t, "HeldRefs after a change to the answer", again.HeldRefs, []*BlockRef{foreign})
}

// TestStoredBlockPutOptsCarriesHeldRefs checks the put options of a stored
// block hold its held-only refs, and that a nil block has none.
func TestStoredBlockPutOptsCarriesHeldRefs(t *testing.T) {
	// Build the options for a block with a ref and a held ref.
	ref, err := BuildBlockRef([]byte("put opts"), nil)
	if err != nil {
		t.Fatal(err)
	}
	child, err := BuildBlockRef([]byte("put opts child"), nil)
	if err != nil {
		t.Fatal(err)
	}
	held, err := BuildBlockRef([]byte("put opts held"), nil)
	if err != nil {
		t.Fatal(err)
	}
	opts := (&StoredBlock{Refs: []*BlockRef{child}, HeldRefs: []*BlockRef{held}, RefsSource: RefsAsserted}).PutOpts(ref)

	// The options keep the two lists apart.
	requireRefs(t, "PutOpts Refs", opts.GetRefs(), []*BlockRef{child})
	requireRefs(t, "PutOpts HeldRefs", opts.GetHeldRefs(), []*BlockRef{held})
	if (*StoredBlock)(nil).GetHeldRefs() != nil {
		t.Fatal("a nil block has held refs")
	}
}
