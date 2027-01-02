package space_world_ops

import (
	"context"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_canvas "github.com/s4wave/spacewave/sdk/canvas"
)

func setupCanvasWithEdges(tb testing.TB, edgeCount int) (*world_testbed.Testbed, string) {
	tb.Helper()
	ctx := context.Background()
	wtb, err := world_testbed.Default(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(wtb.Release)

	const objKey = "canvas-bench"
	state := &s4wave_canvas.CanvasState{
		Nodes: map[string]*s4wave_canvas.CanvasNode{
			"hub":  {Id: "hub"},
			"keep": {Id: "keep"},
		},
		Edges: make([]*s4wave_canvas.CanvasEdge, 0, edgeCount+1),
	}
	for i := range edgeCount {
		state.Edges = append(state.Edges, &s4wave_canvas.CanvasEdge{
			Id:           "e-" + strconv.Itoa(i),
			SourceNodeId: "hub",
			TargetNodeId: "keep",
		})
	}
	state.Edges = append(state.Edges, &s4wave_canvas.CanvasEdge{
		Id:           "survive",
		SourceNodeId: "keep",
		TargetNodeId: "keep",
	})

	tx, err := wtb.Engine.NewTransaction(ctx, true)
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Discard()
	obj, _, err := world.CreateWorldObject(ctx, tx, objKey, func(bcs *block.Cursor) error {
		return s4wave_canvas.WriteCanvasState(ctx, bcs, nil, state)
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		tb.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		tb.Fatal(err)
	}
	return wtb, objKey
}

func TestCanvasRemoveNodeOpRemovesIncidentEdges(t *testing.T) {
	ctx := context.Background()
	wtb, objKey := setupCanvasWithEdges(t, 200)

	tx, err := wtb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	op := NewCanvasRemoveNodeOp(objKey, []string{"hub"})
	if _, err := op.ApplyWorldOp(ctx, wtb.Logger, tx, ""); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	rtx, err := wtb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	var after *s4wave_canvas.CanvasState
	_, _, err = world.AccessWorldObject(ctx, rtx, objKey, false, func(bcs *block.Cursor) error {
		var uerr error
		after, uerr = s4wave_canvas.UnmarshalCanvasState(ctx, bcs)
		return uerr
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := after.GetNodes()["hub"]; exists {
		t.Fatal("hub node was not removed")
	}
	if len(after.GetEdges()) != 1 || after.GetEdges()[0].GetId() != "survive" {
		t.Fatalf("unexpected remaining edges: %v", after.GetEdges())
	}
}

func BenchmarkCanvasRemoveNodeOpScaling(b *testing.B) {
	for _, n := range []int{500, 5000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			ctx := context.Background()
			wtb, objKey := setupCanvasWithEdges(b, n)
			op := NewCanvasRemoveNodeOp(objKey, []string{"hub"})
			b.ResetTimer()
			for b.Loop() {
				tx, err := wtb.Engine.NewTransaction(ctx, true)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := op.ApplyWorldOp(ctx, wtb.Logger, tx, ""); err != nil {
					tx.Discard()
					b.Fatal(err)
				}
				tx.Discard()
			}
		})
	}
}
