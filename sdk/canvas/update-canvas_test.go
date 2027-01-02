package s4wave_canvas

import (
	"strconv"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// readStoredCanvas reads the Canvas state the World holds at objKey.
func readStoredCanvas(t *testing.T, ws world.WorldState, objKey string) *CanvasState {
	t.Helper()
	var state *CanvasState
	_, _, err := world.AccessWorldObject(t.Context(), ws, objKey, false, func(bcs *block.Cursor) error {
		var err error
		state, err = UnmarshalCanvasState(t.Context(), bcs)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// TestUpdateCanvasKeepsOtherEdits checks that an edit through one resource
// keeps the edits others made since it last read the Canvas, whether they
// came before it or at the same time.
func TestUpdateCanvasKeepsOtherEdits(t *testing.T) {
	// Store a Canvas with one node.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	const objKey = "canvas/shared"
	initial := &CanvasState{Nodes: map[string]*CanvasNode{"base": {Id: "base"}}}
	obj, _, err := world.CreateWorldObject(ctx, tb.WorldState, objKey, func(bcs *block.Cursor) error {
		return WriteCanvasState(ctx, bcs, nil, initial)
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}

	// Two clients without a watch both start from the initial state.
	first := NewCanvasResource(nil, tb.Engine, objKey, initial.CloneVT())
	t.Cleanup(first.Close)
	second := NewCanvasResource(nil, tb.Engine, objKey, initial.CloneVT())
	t.Cleanup(second.Close)

	// The second edit keeps the first, in the World and in its response.
	add := func(r *CanvasResource, id string) *CanvasState {
		t.Helper()
		resp, err := r.UpdateCanvas(ctx, &UpdateCanvasRequest{SetNodes: map[string]*CanvasNode{id: {Id: id}}})
		if err != nil {
			t.Error(err)
		}
		return resp.GetState()
	}
	add(first, "first")
	got := add(second, "second")
	for _, state := range []*CanvasState{got, readStoredCanvas(t, tb.WorldState, objKey)} {
		for _, id := range []string{"base", "first", "second"} {
			requireCanvasNode(t, state, id)
		}
	}

	// Edits made at the same time through one resource all stand.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() { add(first, "n"+strconv.Itoa(i)) })
	}
	wg.Wait()
	stored := readStoredCanvas(t, tb.WorldState, objKey)
	for i := range 8 {
		requireCanvasNode(t, stored, "n"+strconv.Itoa(i))
	}
}
