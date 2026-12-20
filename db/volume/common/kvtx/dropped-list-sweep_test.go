package kvtx

import (
	"fmt"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
)

// TestDroppedListSweep checks that the sweep refuses a Volume that keeps its
// lists, and that on a Volume that dropped them it deletes every list the
// Volume wrote before the drop and nothing else: the roots read, every block
// reads, and a root moves onto a block whose list it deleted. Turning it off,
// on again and off again works, and a closed Volume refuses it.
func TestDroppedListSweep(t *testing.T) {
	store := newGuardedStore(t)

	// Land a tree with lists on a Volume that keeps them, which refuses the
	// sweep.
	v, _ := openConfVolume(t, store, &store_kvtx.Config{})
	tr := make(testTree)
	a := tr.add(t, "A")
	tr.add(t, "B")
	p := tr.add(t, "P", "A", "B")
	if err := v.SetBucketRoots(t.Context(), "b", tr.entries("A", "B", "P"), []block.NamedRoot{{Name: "head", Ref: p}}); err != nil {
		t.Fatal(err)
	}

	// Land more lists than three sweep batches hold, under one root.
	names := make([]string, 0, 3*obsoleteSweepKeys)
	for i := range 3 * obsoleteSweepKeys {
		names = append(names, fmt.Sprintf("L%d", i))
		tr.add(t, names[i], "A")
	}
	top := tr.add(t, "T", names...)
	if err := v.SetBucketRoots(t.Context(), "b", tr.entries(append(names, "T")...), []block.NamedRoot{{Name: "many", Ref: top}}); err != nil {
		t.Fatal(err)
	}
	if listed, err := v.HasChildLists(t.Context(), []*block.BlockRef{a, p}); err != nil || !listed[0] || !listed[1] {
		t.Fatalf("lists before the drop %v %v, want both", listed, err)
	}
	if err := v.SetDroppedListSweep(true); err == nil {
		t.Fatal("sweep started on a Volume that keeps its lists")
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}

	// Drop the lists and sweep them, turning the sweep off at once and on
	// again, which resumes past the keys deleted before the stop.
	v, _ = openConfVolume(t, store, &store_kvtx.Config{SkipChildLists: true})
	if err := v.SetDroppedListSweep(true); err != nil {
		t.Fatal(err)
	}
	if err := v.SetDroppedListSweep(false); err != nil {
		t.Fatal(err)
	}
	sweepDroppedLists(t, v)
	if running, deleted, finished := v.DroppedListSweepStatus(); running || deleted < uint64(len(tr)) || !finished {
		t.Fatalf("status running=%v deleted=%d finished=%v, want stopped, a list per block deleted, finished", running, deleted, finished)
	}

	// No list is left; the roots and blocks read, and a root moves onto a
	// block whose list the sweep deleted.
	requireListless(t, v, tr, p)
	if err := v.SetBucketRoots(t.Context(), "b", nil, []block.NamedRoot{{Name: "leaf", Ref: a}}); err != nil {
		t.Fatalf("root onto a swept block: %v", err)
	}

	// A finished sweep does not start again, and off is idempotent.
	if err := v.SetDroppedListSweep(true); err != nil {
		t.Fatal(err)
	}
	if running, _, finished := v.DroppedListSweepStatus(); running || !finished {
		t.Fatal("finished sweep started again")
	}
	if err := v.SetDroppedListSweep(false); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	if err := v.SetDroppedListSweep(true); err == nil {
		t.Fatal("sweep started on a closed Volume")
	}
}

// sweepDroppedLists turns the sweep on, waits for it to finish, and turns it
// off.
func sweepDroppedLists(t *testing.T, v *Volume) {
	t.Helper()
	if err := v.SetDroppedListSweep(true); err != nil {
		t.Fatal(err)
	}
	v.dropSweep.mtx.Lock()
	done := v.dropSweep.done
	v.dropSweep.mtx.Unlock()
	select {
	case <-done:
	case <-t.Context().Done():
		t.Fatal("sweep did not finish")
	}
	if err := v.SetDroppedListSweep(false); err != nil {
		t.Fatal(err)
	}
}

// TestDroppedListSweepStopsWhenKept checks that a sweep started on a Volume
// that dropped its lists deletes nothing once its state no longer records the
// drop, as after a recount that rebuilt the lists.
func TestDroppedListSweepStopsWhenKept(t *testing.T) {
	// Land a list, then drop the lists.
	store := newGuardedStore(t)
	v, _ := openConfVolume(t, store, &store_kvtx.Config{})
	tr := make(testTree)
	a := tr.add(t, "A")
	if err := v.SetBucketRoots(t.Context(), "b", tr.entries("A"), []block.NamedRoot{{Name: "head", Ref: a}}); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	v, _ = openConfVolume(t, store, &store_kvtx.Config{SkipChildLists: true})

	// Clear the drop in the state, as a rebuilding recount would.
	err := v.withDirectAtomic(t.Context(), func(p *physicalTx) error {
		state, err := p.rec.GetState(t.Context())
		if err != nil {
			return err
		}
		state.ListsDropped = false
		return p.rec.SetState(t.Context(), state)
	})
	if err != nil {
		t.Fatal(err)
	}

	// The sweep stops without deleting the list.
	if err := v.SetDroppedListSweep(true); err != nil {
		t.Fatal(err)
	}
	v.dropSweep.mtx.Lock()
	done := v.dropSweep.done
	v.dropSweep.mtx.Unlock()
	<-done
	if _, deleted, finished := v.DroppedListSweepStatus(); deleted != 0 || finished {
		t.Fatalf("deleted=%d finished=%v, want nothing deleted and unfinished", deleted, finished)
	}
	if listed, err := v.HasChildLists(t.Context(), []*block.BlockRef{a}); err != nil || !listed[0] {
		t.Fatalf("list after a stopped sweep %v %v, want kept", listed, err)
	}
}
