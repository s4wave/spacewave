package kvtx

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
)

// TestListlessVolume checks that a Volume opened with SkipChildLists stores
// bytes and moves roots without writing child lists or counts, records
// ListsDropped, and from then on never frees: an adoption and frees refuse,
// and an open with frees on and the switch off keeps the collector from
// freeing, so every block a root reaches still reads.
func TestListlessVolume(t *testing.T) {
	store := newGuardedStore(t)
	v, _ := openConfVolume(t, store, &store_kvtx.Config{SkipChildLists: true})

	// Land a tree under a root, and a second root over a stored block.
	tr := make(testTree)
	a := tr.add(t, "A")
	tr.add(t, "B")
	p := tr.add(t, "P", "A", "B")
	if err := v.SetBucketRoots(t.Context(), "b", tr.entries("A", "B", "P"), []block.NamedRoot{{Name: "head", Ref: p}}); err != nil {
		t.Fatal(err)
	}
	if err := v.SetBucketRoots(t.Context(), "b", nil, []block.NamedRoot{{Name: "leaf", Ref: a}}); err != nil {
		t.Fatal(err)
	}

	// A root onto a block nothing stores is refused.
	missing, err := block.BuildBlockRef([]byte("missing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	err = v.SetBucketRoots(t.Context(), "b", nil, []block.NamedRoot{{Name: "lost", Ref: missing}})
	if !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("root onto a missing block: %v, want not found", err)
	}

	// A cache fill whose refs were copied, not decoded, stores the bytes
	// with no list and no fill root.
	f := tr.add(t, "F", "A")
	tr["F"].RefsKnown = false
	err = v.withDirectOptimistic(t.Context(), func(px *physicalTx) error {
		existed, drops, err := v.landFill(t.Context(), px, "b", tr.entries("F"))
		if err == nil && (len(existed) != 1 || existed[0] || drops.Blocks+drops.Holes+len(drops.At) != 0) {
			t.Fatalf("fill existed %v drops %+v, want one new block and no drops", existed, drops)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := v.GetBlock(t.Context(), f); err != nil || !found {
		t.Fatalf("filled block found=%v err=%v", found, err)
	}

	// A lease renewal holds a released root on a listless block again,
	// since its bytes are stored, and loses its stage only on a Volume that
	// keeps its lists.
	err = v.withDirectOptimistic(t.Context(), func(px *physicalTx) error {
		current := []block.NamedRoot{{Name: "stage", Ref: a}}
		stageOf := map[string]string{"stage": "s"}
		for _, dropped := range []bool{true, false} {
			moves, lost, err := rehold(t.Context(), px, "", "lease", current, stageOf, dropped)
			if err != nil {
				return err
			}
			if dropped != (len(moves) == 1 && len(lost) == 0) {
				t.Fatalf("rehold dropped=%v: moves %d lost %v", dropped, len(moves), lost)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The roots read back, every block reads, and no block has a list.
	requireListless(t, v, tr, p)

	// The state records the drop, unadopted with frees off, and an adoption
	// refuses.
	state := livenessState(t, v)
	if !state.GetListsDropped() || state.GetFrees() || state.GetAdoption() != block_gc.Adoption_ADOPTION_UNADOPTED {
		t.Fatalf("state dropped=%v frees=%v adoption=%v, want dropped, frees off, unadopted",
			state.GetListsDropped(), state.GetFrees(), state.GetAdoption())
	}
	if _, err := v.Adopt(t.Context()); !errors.Is(err, block_gc.ErrListsDropped) {
		t.Fatalf("adopt: %v, want ErrListsDropped", err)
	}
	if !v.ListsDropped() {
		t.Fatal("ListsDropped false on a listless Volume")
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopened with frees on and the switch off, the Volume records frees
	// off, and even a collector that frees, as the fixture installs, frees
	// nothing once the root lets go: the Volume stays unadopted.
	v, _ = openConfVolume(t, store, &store_kvtx.Config{CollectorFrees: true})
	if state := livenessState(t, v); state.GetFrees() || !v.ListsDropped() {
		t.Fatalf("reopen frees=%v dropped=%v, want frees off and dropped", state.GetFrees(), v.ListsDropped())
	}
	if err := v.SetBucketRoots(t.Context(), "b", nil, []block.NamedRoot{{Name: "head", Previous: p}}); err != nil {
		t.Fatal(err)
	}

	// Without the switch the Volume still lands listless: a block lands with
	// no list, and a root moves onto a block stored without one.
	c := tr.add(t, "C", "F")
	if err := v.SetBucketRoots(t.Context(), "b", tr.entries("C"), []block.NamedRoot{{Name: "next", Ref: c}}); err != nil {
		t.Fatal(err)
	}
	if err := v.SetBucketRoots(t.Context(), "b", nil, []block.NamedRoot{{Name: "next", Ref: f, Previous: c}}); err != nil {
		t.Fatalf("root onto a listless block without the switch: %v", err)
	}
	if listed, err := v.HasChildLists(t.Context(), []*block.BlockRef{c}); err != nil || listed[0] {
		t.Fatalf("block landed with a list after the switch went off: %v %v", listed, err)
	}
	collectAll(t, v)
	requireReads(t, v, tr, "A", "B", "P", "F", "C")
	if _, err := block_gc.SetFrees(t.Context(), collectorStore{v: v}, true); !errors.Is(err, block_gc.ErrListsDropped) {
		t.Fatalf("set frees: %v, want ErrListsDropped", err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	// The switch with frees on refuses to open.
	_, err = NewVolume(t.Context(), "test/liveness", store_kvkey.NewDefaultKVKey(), store, &store_kvtx.Config{SkipChildLists: true, CollectorFrees: true}, false, false, nil, nil)
	if err == nil {
		t.Fatal("open with skip_child_lists and collector_frees succeeded")
	}
}

// requireListless checks that the root head holds head, that every block of
// tr reads its bytes, and that the Volume keeps no child list for any.
func requireListless(t *testing.T, v *Volume, tr testTree, head *block.BlockRef) {
	t.Helper()
	got, err := v.GetBucketRoot(t.Context(), "b", "head")
	if err != nil || !got.EqualsRef(head) {
		t.Fatalf("head root %v err %v, want %v", got.MarshalString(), err, head.MarshalString())
	}
	names := make([]string, 0, len(tr))
	refs := make([]*block.BlockRef, 0, len(tr))
	for name, entry := range tr {
		names = append(names, name)
		refs = append(refs, entry.Ref)
	}
	requireReads(t, v, tr, names...)
	listed, err := v.HasChildLists(t.Context(), refs)
	if err != nil {
		t.Fatal(err)
	}
	for i, ok := range listed {
		if ok {
			t.Fatalf("block %s has a child list on a listless Volume", names[i])
		}
	}
}

// TestCheckListless checks the open's refusals of skip_child_lists: frees on,
// the held format, a sweeping settle, a parked block while Open, and an
// adoption or release in progress, which the drop would end without deleting
// its records. A Volume that already dropped its lists, Settled or Open
// unparked and unadopted, opens.
func TestCheckListless(t *testing.T) {
	open := &block_gc.LivenessState{Generation: block_gc.Generation_GENERATION_OPEN}
	for _, tc := range []struct {
		name               string
		conf               *store_kvtx.Config
		state              *block_gc.LivenessState
		parked, frees, fmt bool
		ok                 bool
	}{
		{name: "open", state: open, ok: true},
		{name: "settled", state: &block_gc.LivenessState{Generation: block_gc.Generation_GENERATION_SETTLED}, ok: true},
		{name: "adopted", state: &block_gc.LivenessState{Adoption: block_gc.Adoption_ADOPTION_ADOPTED}, ok: true},
		{name: "dropped adopting", state: &block_gc.LivenessState{ListsDropped: true, Adoption: block_gc.Adoption_ADOPTION_ADOPTING}, ok: true},
		{name: "frees", state: open, frees: true},
		{name: "held format", state: open, fmt: true},
		{name: "stamp", conf: &store_kvtx.Config{StampHeldFormat: true}, state: open},
		{name: "sweeping", state: &block_gc.LivenessState{Generation: block_gc.Generation_GENERATION_SWEEPING}},
		{name: "parked", state: open, parked: true},
		{name: "adopting", state: &block_gc.LivenessState{Adoption: block_gc.Adoption_ADOPTION_ADOPTING}},
		{name: "releasing", state: &block_gc.LivenessState{Release: &block_gc.Release{Block: []byte{1}}}},
	} {
		err := checkListless(tc.conf, tc.state, tc.parked, tc.frees, tc.fmt)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}
