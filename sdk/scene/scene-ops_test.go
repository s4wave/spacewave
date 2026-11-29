package s4wave_scene

import (
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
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
