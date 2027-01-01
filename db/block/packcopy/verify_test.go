package packcopy

import (
	"bytes"
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// verifyFixture is a finished copy of a small tree.
type verifyFixture struct {
	// root is the tree's root, node one child with a leaf below it.
	root, node, leaf *typedBlock
	// target holds the copy's blocks.
	target mapSource
	// lists holds their child lists.
	lists kvtx.Store
	// queue is kept across passes, nil to start each from nothing.
	queue kvtx.Store
}

// newVerifyFixture builds the copy as a good pass leaves it.
func newVerifyFixture(t *testing.T) *verifyFixture {
	t.Helper()
	f := &verifyFixture{target: make(mapSource), lists: store_kvtx_inmem.NewStore()}
	f.leaf = newTypedBlock(t, "leaf")
	f.node = newTypedBlock(t, "node", "leaf", f.leaf)
	other := newTypedBlock(t, "other", "leaf", newTypedBlock(t, "leaf two"))
	otherLeaf := newTypedBlock(t, "leaf two")
	f.root = newTypedBlock(t, "root", "node", f.node, "node", other)
	f.put(t, f.leaf)
	f.put(t, otherLeaf)
	f.put(t, f.node, f.leaf)
	f.put(t, other, otherLeaf)
	f.put(t, f.root, f.node, other)
	return f
}

// put stores b with its children in its pack and its child list.
func (f *verifyFixture) put(t *testing.T, b *typedBlock, kids ...*typedBlock) {
	t.Helper()
	refs := make([]*block.BlockRef, len(kids))
	for i, kid := range kids {
		refs[i] = kid.ref
	}
	f.target[b.ref.MarshalString()] = &block.StoredBlock{Data: b.data, Refs: refs, RefsSource: block.RefsAsserted}
	f.list(t, b, refs)
}

// list writes the child list of b.
func (f *verifyFixture) list(t *testing.T, b *typedBlock, refs []*block.BlockRef) {
	t.Helper()
	if err := RecordChildLists(t.Context(), f.lists, []*block.PutBatchEntry{{Ref: b.ref, Data: b.data, Refs: refs}}); err != nil {
		t.Fatal(err)
	}
}

// verify runs a whole pass and returns the faults by block.
func (f *verifyFixture) verify(t *testing.T) (*VerifyResult, map[string]string) {
	t.Helper()
	faults := make(map[string]string)
	queue := f.queue
	if queue == nil {
		queue = store_kvtx_inmem.NewStore()
	}
	result, err := Verify(t.Context(), &VerifyOptions{
		Roots:  []*block.BlockRef{f.root.ref},
		Target: f.target,
		Lists:  f.lists,
		Queue:  queue,
		Typer:  lineTyper{root: "node"},
		Fault:  func(ref *block.BlockRef, fault string) { faults[ref.MarshalString()] = fault },
	})
	if err != nil {
		t.Fatal(err)
	}
	return result, faults
}

// TestVerify checks that a good copy passes, and that a copy with one block
// removed, one byte changed, one ref dropped from a child list or from a pack,
// or one child list lost does not.
func TestVerify(t *testing.T) {
	// A good copy passes.
	good := newVerifyFixture(t)
	if result, faults := good.verify(t); !result.Good() || result.Blocks != 5 || result.Undecoded != 0 {
		t.Fatalf("a good copy gave %+v, %v", result, faults)
	}

	// Each kind of damage fails, and names its block or its reason.
	for _, tc := range []struct {
		name string
		// damage breaks the copy.
		damage func(t *testing.T, f *verifyFixture)
		// fault is the fault of the damaged node, or absent the reason.
		fault, absent string
	}{
		{name: "block removed", absent: ReasonMissing, damage: func(_ *testing.T, f *verifyFixture) {
			delete(f.target, f.leaf.ref.MarshalString())
		}},
		{name: "byte changed", absent: ReasonCorrupt, damage: func(_ *testing.T, f *verifyFixture) {
			stored := *f.target[f.leaf.ref.MarshalString()]
			stored.Data = bytes.Clone(stored.Data)
			stored.Data[0] ^= 1
			f.target[f.leaf.ref.MarshalString()] = &stored
		}},
		{name: "ref dropped from the list", fault: FaultList, damage: func(t *testing.T, f *verifyFixture) {
			f.list(t, f.node, nil)
		}},
		{name: "ref dropped from the pack", fault: FaultPackRefs, damage: func(_ *testing.T, f *verifyFixture) {
			stored := *f.target[f.node.ref.MarshalString()]
			stored.Refs = nil
			f.target[f.node.ref.MarshalString()] = &stored
		}},
		{name: "list lost", fault: FaultNoList, damage: func(t *testing.T, f *verifyFixture) {
			lists := store_kvtx_inmem.NewStore()
			for key, stored := range f.target {
				if key == f.node.ref.MarshalString() {
					continue
				}
				ref, err := block.UnmarshalBlockRefB58(key)
				if err != nil {
					t.Fatal(err)
				}
				if err := RecordChildLists(context.Background(), lists, []*block.PutBatchEntry{stored.PutBatchEntry(ref)}); err != nil {
					t.Fatal(err)
				}
			}
			f.lists = lists
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVerifyFixture(t)
			tc.damage(t, f)
			result, faults := f.verify(t)
			if result.Good() {
				t.Fatalf("the damaged copy passed: %+v", result)
			}
			if faults[f.node.ref.MarshalString()] != tc.fault {
				t.Fatalf("faults %v, want %q on the node", faults, tc.fault)
			}
			if tc.absent != "" && result.Absent[tc.absent] != 1 {
				t.Fatalf("absent %v, want one %s", result.Absent, tc.absent)
			}
		})
	}
}

// TestVerifyAfter checks that a pass over the queue of a finished one reads only
// the blocks a new root adds, and finds the damage among them.
func TestVerifyAfter(t *testing.T) {
	for _, damaged := range []bool{false, true} {
		// Finish a pass, then add a root with one new child and one old.
		f := newVerifyFixture(t)
		f.queue = store_kvtx_inmem.NewStore()
		if result, faults := f.verify(t); !result.Good() {
			t.Fatalf("the first pass gave %+v, %v", result, faults)
		}
		added := newTypedBlock(t, "added", "leaf", f.leaf)
		f.root = newTypedBlock(t, "root two", "node", f.node, "node", added)
		f.put(t, added, f.leaf)
		f.put(t, f.root, f.node, added)
		if damaged {
			delete(f.target, added.ref.MarshalString())
		}

		// Only the new root and its new child are read.
		result, faults := f.verify(t)
		if damaged {
			if result.Good() || result.Blocks != 1 || faults[added.ref.MarshalString()] != ReasonMissing {
				t.Fatalf("a new block that is missing gave %+v, %v", result, faults)
			}
		} else if !result.Good() || result.Blocks != 2 {
			t.Fatalf("a good addition gave %+v, %v", result, faults)
		}
	}
}

// TestVerifyUndecoded checks that a block only its recorded refs vouch for is a
// fault, though its pack and its child list agree, and that a type which
// arrives after the block was read without one decodes it.
func TestVerifyUndecoded(t *testing.T) {
	// Lose the leaf of a node from the copy, its pack's refs and its list. The
	// root reaches the node without a type.
	f := newVerifyFixture(t)
	f.root = newTypedBlock(t, "root", "-", f.node)
	f.put(t, f.root, f.node)
	f.put(t, f.node)
	delete(f.target, f.leaf.ref.MarshalString())
	result, faults := f.verify(t)
	if result.Good() || result.Undecoded != 1 || faults[f.node.ref.MarshalString()] != FaultUntyped+FaultLeafSuffix {
		t.Fatalf("an untyped block that lost a ref gave %+v, %v", result, faults)
	}

	// A type that does not decode the node is a fault too.
	f.root = newTypedBlock(t, "root", "blob", f.node)
	f.put(t, f.root, f.node)
	result, faults = f.verify(t)
	if result.Good() || result.Undecoded != 1 || faults[f.node.ref.MarshalString()] != FaultUndecoded+FaultLeafSuffix {
		t.Fatalf("an undecodable block gave %+v, %v", result, faults)
	}

	// Reach the node without a type first, then with one from a block below.
	// The type shows the lost ref, and the leaf below it as missing.
	late := newTypedBlock(t, "late", "node", f.node)
	f.root = newTypedBlock(t, "root", "-", f.node, "node", late)
	f.put(t, late, f.node)
	f.put(t, f.root, f.node, late)
	result, faults = f.verify(t)
	if result.Undecoded != 0 || result.Absent[ReasonMissing] != 1 || faults[f.leaf.ref.MarshalString()] != ReasonMissing || faults[f.node.ref.MarshalString()] == "" {
		t.Fatalf("a node typed late gave %+v, %v", result, faults)
	}

	// Whole again, that copy passes.
	f.put(t, f.leaf)
	f.put(t, f.node, f.leaf)
	if result, faults = f.verify(t); !result.Good() {
		t.Fatalf("a good copy with a node typed late gave %+v, %v", result, faults)
	}
}

// TestMirrorPacksRefusesStale checks that a mirror directory with a pack the
// store no longer holds is refused.
func TestMirrorPacksRefusesStale(t *testing.T) {
	// Mirror two packs.
	bucket, client := s3test.New(t)
	dir := t.TempDir()
	for _, id := range []string{"a", "b"} {
		if err := client.PutObject(t.Context(), s3test.BucketName, "v3/packs/"+id, []byte("pack "+id), "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
	}
	if result, err := MirrorPacks(t.Context(), client, s3test.BucketName, "v3/", dir); err != nil || result.Fetched != 2 {
		t.Fatalf("mirror: %+v, %v", result, err)
	}

	// Lose one from the store.
	if err := client.DeleteObject(t.Context(), s3test.BucketName, "v3/packs/a"); err != nil {
		t.Fatal(err)
	}
	if n := len(bucket.Keys("v3/packs/")); n != 1 {
		t.Fatalf("the store holds %d packs, want 1", n)
	}
	if _, err := MirrorPacks(t.Context(), client, s3test.BucketName, "v3/", dir); err == nil {
		t.Fatal("a mirror with a pack the store lost passed")
	}
}
