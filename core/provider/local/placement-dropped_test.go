package provider_local

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// droppedTracker is a child list reader that keeps no lists and reports
// whether it dropped them.
type droppedTracker struct{ dropped bool }

// HasChildLists reports no list for any ref.
func (droppedTracker) HasChildLists(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
	return make([]bool, len(refs)), nil
}

// ListsDropped reports whether the tracker dropped its lists.
func (d droppedTracker) ListsDropped() bool { return d.dropped }

// TestPlacementLiveListsDropped checks that a bucket reclaim keeps every
// block of a volume that dropped its child lists, though none has a list and
// the local store holds none, so the pack cleaner retires no pack holding
// one.
func TestPlacementLiveListsDropped(t *testing.T) {
	refs := make([]*block.BlockRef, 3)
	for i := range refs {
		ref, err := block.BuildBlockRef([]byte{byte(i + 1)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = ref
	}
	p := &placementState{tracker: droppedTracker{dropped: true}}
	live, err := p.live(t.Context(), refs)
	if err != nil {
		t.Fatal(err)
	}
	for i, ok := range live {
		if !ok {
			t.Fatalf("block %d not live on a volume that dropped its lists", i)
		}
	}
	if !listsDropped(droppedTracker{dropped: true}) || listsDropped(droppedTracker{}) || listsDropped(nil) {
		t.Fatal("listsDropped misreports the tracker")
	}
}
