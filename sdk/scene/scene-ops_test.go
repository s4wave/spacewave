package s4wave_scene

import (
	"math"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"golang.org/x/sync/errgroup"
)

// TestPlaceSpatialFrame places an object and a new SpatialTag in a new
// Scene's root frame and checks the frame, both quads, and the refusals that
// keep the tree a tree of frames.
func TestPlaceSpatialFrame(t *testing.T) {
	// Start a World with the Scene operations.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-scene-ops", tb.EngineID, world.NewSchema(SceneTypes).LookupOp)
	if _, err := tb.Bus.AddController(ctx, opc, nil); err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(tb.Engine, true)
	now := timestamppb.Now()

	// Create the Scene, which creates its root frame.
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateSceneOp{ObjectKey: "scene/a", Name: "Room", Timestamp: now}, ""); err != nil {
		t.Fatalf("create scene: %v", err)
	}
	root := RootFrameKey("scene/a")
	if typ, err := world_types.GetObjectType(ctx, ws, root); err != nil || typ != SpatialFrameTypeID {
		t.Fatalf("root frame type = %q, %v", typ, err)
	}

	// Place the Scene object itself, as any existing object, on the root.
	place := &PlaceSpatialFrameOp{
		FrameKey:  "frame/a",
		ParentKey: root,
		ObjectKey: "scene/a",
		Transform: &Transform{Position: &Vec3{X: 1.5, Y: 0, Z: -2}, Orientation: &Quat{W: 1}, Scale: 1},
		Timestamp: now,
	}
	if _, _, err := ws.ApplyWorldOp(ctx, place, ""); err != nil {
		t.Fatalf("place: %v", err)
	}
	for _, q := range []world.GraphQuad{
		world.NewGraphQuadWithKeys("frame/a", PredSpatialParent.String(), root, ""),
		world.NewGraphQuadWithKeys("scene/a", PredSpatialFrame.String(), "frame/a", ""),
	} {
		quads, err := ws.LookupGraphQuads(ctx, q, 1)
		if err != nil || len(quads) != 1 {
			t.Fatalf("quad %s %s %s: %d, %v", q.GetSubject(), q.GetPredicate(), q.GetObj(), len(quads), err)
		}
	}
	obj, _, err := ws.GetObject(ctx, "frame/a")
	if err != nil {
		t.Fatal(err)
	}
	var stored *SpatialFrame
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		stored, err = block.UnmarshalBlock[SpatialFrame](ctx, bcs)
		return err
	})
	world.ReleaseObjectState(obj)
	if err != nil || stored.GetTransform().GetPosition().GetX() != 1.5 {
		t.Fatalf("stored frame = %v, %v", stored, err)
	}

	// Create a tag and place it, as a person places a printed tag.
	tag := &CreateSpatialTagOp{ObjectKey: "tag/a", Family: SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG36H11, TagId: 3, Size: 0.16, Timestamp: now}
	if _, _, err := ws.ApplyWorldOp(ctx, tag, ""); err != nil {
		t.Fatalf("create tag: %v", err)
	}
	if typ, err := world_types.GetObjectType(ctx, ws, "tag/a"); err != nil || typ != SpatialTagTypeID {
		t.Fatalf("tag type = %q, %v", typ, err)
	}
	placeTag := &PlaceSpatialFrameOp{FrameKey: "frame/tag", ParentKey: root, ObjectKey: "tag/a", Transform: IdentityTransform(), Timestamp: now}
	if _, _, err := ws.ApplyWorldOp(ctx, placeTag, ""); err != nil {
		t.Fatalf("place tag: %v", err)
	}

	// Refuse a tag of no family or no size.
	for name, op := range map[string]*CreateSpatialTagOp{
		"no family": {ObjectKey: "tag/b", Size: 0.16, Timestamp: now},
		"no size":   {ObjectKey: "tag/b", Family: SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG36H11, Timestamp: now},
	} {
		if _, _, err := ws.ApplyWorldOp(ctx, op, ""); err == nil {
			t.Fatalf("%s: created", name)
		}
	}

	// Refuse a parent that is not a frame, a missing object, an object placed
	// already and a zero scale.
	for name, op := range map[string]*PlaceSpatialFrameOp{
		"parent not a frame": {FrameKey: "frame/b", ParentKey: "scene/a", Transform: IdentityTransform(), Timestamp: now},
		"missing object":     {FrameKey: "frame/b", ParentKey: root, ObjectKey: "nothing", Transform: IdentityTransform(), Timestamp: now},
		"placed already":     {FrameKey: "frame/b", ParentKey: root, ObjectKey: "tag/a", Transform: IdentityTransform(), Timestamp: now},
		"zero scale":         {FrameKey: "frame/b", ParentKey: root, Transform: &Transform{}, Timestamp: now},
	} {
		if _, _, err := ws.ApplyWorldOp(ctx, op, ""); err == nil {
			t.Fatalf("%s: placed", name)
		}
		left, found, _ := ws.GetObject(ctx, "frame/b")
		world.ReleaseObjectState(left)
		if found {
			t.Fatalf("%s: left frame/b behind", name)
		}
	}
}

// TestPinGraphNode pins two nodes of a graph layer at once and checks that
// both pins are kept, that a put of the layer keeps them, that an unset
// position unpins one, and that a pin of a layer that is not a graph or of a
// position that is not finite is refused.
func TestPinGraphNode(t *testing.T) {
	// Start a World with the Scene operations and a Scene with a graph layer.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-scene-pins", tb.EngineID, world.NewSchema(SceneTypes).LookupOp)
	if _, err := tb.Bus.AddController(ctx, opc, nil); err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(tb.Engine, true)
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateSceneOp{ObjectKey: "scene/a", Name: "Room", Timestamp: timestamppb.Now()}, ""); err != nil {
		t.Fatal(err)
	}
	graph := func(typeID string) *SceneLayer {
		return &SceneLayer{Id: "graph", Body: &SceneLayer_Graph{Graph: &GraphLayer{
			Sources: []*GraphSource{{Source: &GraphSource_TypeId{TypeId: typeID}}},
		}}}
	}
	put := func(layer *SceneLayer) {
		t.Helper()
		if _, _, err := ws.ApplyWorldOp(ctx, &PutSceneLayerOp{ObjectKey: "scene/a", Layer: layer}, ""); err != nil {
			t.Fatalf("put layer: %v", err)
		}
	}
	put(graph("flowgraph"))
	put(&SceneLayer{Id: "splat", Body: &SceneLayer_Splat{Splat: &SplatLayer{ObjectKey: "fs/a", Path: "room.spz"}}})
	pins := func() map[string]*Vec3 {
		t.Helper()
		obj, _, err := ws.GetObject(ctx, "scene/a")
		if err != nil {
			t.Fatal(err)
		}
		defer world.ReleaseObjectState(obj)
		var scene *Scene
		_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			scene, err = UnmarshalScene(ctx, bcs)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return scene.GetLayers()[0].GetGraph().GetPins()
	}

	// Pin two nodes at once; the World serializes the writes and each reruns
	// against the block the other wrote.
	var eg errgroup.Group
	for i, node := range []string{"fg/a", "fg/b"} {
		eg.Go(func() error {
			op := &PinGraphNodeOp{ObjectKey: "scene/a", LayerId: "graph", NodeKey: node, Position: &Vec3{X: float64(i + 1)}}
			_, _, err := ws.ApplyWorldOp(ctx, op, "")
			return err
		})
	}
	if err := eg.Wait(); err != nil {
		t.Fatalf("pin: %v", err)
	}
	if got := pins(); got["fg/a"].GetX() != 1 || got["fg/b"].GetX() != 2 {
		t.Fatalf("pins after two pins = %v", got)
	}

	// A put of the layer with other sources keeps the pins.
	put(graph("spacewave/device"))
	if got := pins(); len(got) != 2 {
		t.Fatalf("pins after put = %v", got)
	}

	// An unset position unpins one node.
	if _, _, err := ws.ApplyWorldOp(ctx, &PinGraphNodeOp{ObjectKey: "scene/a", LayerId: "graph", NodeKey: "fg/a"}, ""); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	if got := pins(); len(got) != 1 || got["fg/b"] == nil {
		t.Fatalf("pins after unpin = %v", got)
	}

	// Refuse a pin of a splat layer, of a missing layer, and of a position
	// that is not finite.
	for name, op := range map[string]*PinGraphNodeOp{
		"splat layer":   {ObjectKey: "scene/a", LayerId: "splat", NodeKey: "fg/a", Position: &Vec3{}},
		"missing layer": {ObjectKey: "scene/a", LayerId: "nothing", NodeKey: "fg/a", Position: &Vec3{}},
		"not finite":    {ObjectKey: "scene/a", LayerId: "graph", NodeKey: "fg/a", Position: &Vec3{X: math.NaN()}},
	} {
		if _, _, err := ws.ApplyWorldOp(ctx, op, ""); err == nil {
			t.Fatalf("%s: pinned", name)
		}
	}
}
