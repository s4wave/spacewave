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

	// Place a live frame under frame/a, turned a quarter about +Y and doubled.
	// The live quad indexes it under its Flowgraph.
	quarter := &Quat{Y: math.Sqrt2 / 2, W: math.Sqrt2 / 2}
	live := &PlaceSpatialFrameOp{
		FrameKey: "frame/live", ParentKey: "frame/a",
		Transform: &Transform{Position: &Vec3{X: 1}, Orientation: quarter, Scale: 2},
		Timestamp: now,
		LivePose:  &LivePose{FlowgraphKey: "flowgraph/a", NodeId: "detector", Port: "poses"},
	}
	if _, _, err := ws.ApplyWorldOp(ctx, live, ""); err != nil {
		t.Fatalf("place live frame: %v", err)
	}
	if frames, err := LiveFrames(ctx, ws, "flowgraph/a"); err != nil || len(frames) != 1 || frames[0] != "frame/live" {
		t.Fatalf("live frames = %v, %v", frames, err)
	}
	if obj, found, err := FrameObject(ctx, ws, "frame/tag"); err != nil || !found || obj != "tag/a" {
		t.Fatalf("frame/tag holds %q, %v, %v", obj, found, err)
	}
	if frame, err := ReadSpatialFrame(ctx, ws, "frame/live"); err != nil || frame.GetLivePose().GetNodeId() != "detector" {
		t.Fatalf("live frame = %v, %v", frame, err)
	}

	// The live frame's point (0, 0, -1) turns to (-1, 0, 0), doubles, moves by
	// (1, 0, 0) into frame/a, then by frame/a's (1.5, 0, -2) into the root.
	resolved, err := ResolveFrame(ctx, ws, "frame/live")
	if err != nil || resolved.Root != root || !resolved.Live {
		t.Fatalf("resolve = %v, %v", resolved, err)
	}
	toRoot := resolved.ToRoot
	if fixed, err := ResolveFrame(ctx, ws, "frame/tag"); err != nil || fixed.Live {
		t.Fatalf("resolve tag frame = %v, %v", fixed, err)
	}
	near := func(name string, got, want *Vec3) {
		t.Helper()
		if math.Abs(got.GetX()-want.GetX())+math.Abs(got.GetY()-want.GetY())+math.Abs(got.GetZ()-want.GetZ()) > 1e-9 {
			t.Fatalf("%s = %v, want %v", name, got, want)
		}
	}
	near("live point in root", toRoot.Apply(&Vec3{Z: -1}), &Vec3{X: 0.5, Z: -2})
	near("inverse", toRoot.Inverse().Apply(&Vec3{X: 0.5, Z: -2}), &Vec3{Z: -1})
	near("compose with inverse", toRoot.Compose(toRoot.Inverse()).Apply(&Vec3{X: 3, Y: 4, Z: 5}), &Vec3{X: 3, Y: 4, Z: 5})

	// A rotation matrix converts to the quaternion that rotates the same way.
	q := QuatFromMatrix([9]float64{0, 0, 1, 0, 1, 0, -1, 0, 0})
	near("matrix quaternion", q.Rotate(&Vec3{Z: -1}), quarter.Rotate(&Vec3{Z: -1}))
	near("half turn", QuatFromMatrix([9]float64{-1, 0, 0, 0, 1, 0, 0, 0, -1}).Rotate(&Vec3{X: 1, Z: 2}), &Vec3{X: -1, Z: -2})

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

	// Anchor the root on the Earth, keeping its placed frames, then clear it.
	anchor := &GeodeticAnchor{Latitude: 37.7749, Longitude: -122.4194, Height: 12.5, Heading: 270}
	if _, _, err := ws.ApplyWorldOp(ctx, &AnchorSpatialFrameOp{FrameKey: root, Anchor: anchor}, ""); err != nil {
		t.Fatalf("anchor: %v", err)
	}
	if frame, err := ReadSpatialFrame(ctx, ws, root); err != nil || !frame.GetAnchor().EqualVT(anchor) || frame.GetCreatedAt() == nil {
		t.Fatalf("anchored root = %v, %v", frame, err)
	}
	if obj, found, err := FrameObject(ctx, ws, "frame/a"); err != nil || !found || obj != "scene/a" {
		t.Fatalf("anchored root lost frame/a: %q, %v, %v", obj, found, err)
	}

	// Refuse a frame with a parent, an object that is not a frame, and an
	// anchor off the Earth.
	for name, op := range map[string]*AnchorSpatialFrameOp{
		"has a parent":  {FrameKey: "frame/a", Anchor: anchor},
		"not a frame":   {FrameKey: "scene/a", Anchor: anchor},
		"latitude 91":   {FrameKey: root, Anchor: &GeodeticAnchor{Latitude: 91}},
		"heading 360":   {FrameKey: root, Anchor: &GeodeticAnchor{Heading: 360}},
		"height is NaN": {FrameKey: root, Anchor: &GeodeticAnchor{Height: math.NaN()}},
	} {
		if _, _, err := ws.ApplyWorldOp(ctx, op, ""); err == nil {
			t.Fatalf("%s: anchored", name)
		}
	}

	// Clearing the anchor leaves the root unanchored.
	if _, _, err := ws.ApplyWorldOp(ctx, &AnchorSpatialFrameOp{FrameKey: root}, ""); err != nil {
		t.Fatalf("clear anchor: %v", err)
	}
	if frame, err := ReadSpatialFrame(ctx, ws, root); err != nil || frame.GetAnchor().SizeVT() != 0 {
		t.Fatalf("cleared root = %v, %v", frame, err)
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

// TestPlaceSpatialFrameMultipleLivePoses checks that a SpatialFrame can bind
// multiple pose tracks across distinct Flowgraphs, indexes every Flowgraph via
// <spatial/live> quads and deduplicates repeated entries in AllLivePoses.
func TestPlaceSpatialFrameMultipleLivePoses(t *testing.T) {
	// Start a World with the Scene operations.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-scene-ops-multi", tb.EngineID, world.NewSchema(SceneTypes).LookupOp)
	if _, err := tb.Bus.AddController(ctx, opc, nil); err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(tb.Engine, true)
	now := timestamppb.Now()

	// Create a Scene and place a SpatialFrame fed by two trackers and an estimator.
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateSceneOp{ObjectKey: "scene/lab", Name: "Lab", Timestamp: now}, ""); err != nil {
		t.Fatalf("create scene: %v", err)
	}
	place := &PlaceSpatialFrameOp{
		FrameKey:  "frame/rover",
		ParentKey: RootFrameKey("scene/lab"),
		Transform: IdentityTransform(),
		Timestamp: now,
		LivePose:  &LivePose{FlowgraphKey: "flowgraph/cam", NodeId: "detector-1", Port: "poses"},
		LivePoses: []*LivePose{
			{FlowgraphKey: "flowgraph/odom", NodeId: "odom-1", Port: "poses"},
			{FlowgraphKey: "flowgraph/cam", NodeId: "detector-1", Port: "poses"},
		},
	}
	if _, _, err := ws.ApplyWorldOp(ctx, place, ""); err != nil {
		t.Fatalf("place multi-live frame: %v", err)
	}

	// Verify both Flowgraphs index the frame and AllLivePoses deduplicates the repeat.
	for _, fg := range []string{"flowgraph/cam", "flowgraph/odom"} {
		frames, err := LiveFrames(ctx, ws, fg)
		if err != nil || len(frames) != 1 || frames[0] != "frame/rover" {
			t.Fatalf("LiveFrames(%s) = %v, %v", fg, frames, err)
		}
	}
	frame, err := ReadSpatialFrame(ctx, ws, "frame/rover")
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	if got := len(frame.AllLivePoses()); got != 2 {
		t.Fatalf("AllLivePoses len = %d, want 2", got)
	}
}

// TestPutFlowgraphLayer checks that a Scene stores and replaces a Flowgraph
// layer by id, refuses an empty Flowgraph key, and refuses graph node pins on
// a Flowgraph layer.
func TestPutFlowgraphLayer(t *testing.T) {
	// Start a World with the Scene operations and create a Scene.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-flowgraph-layer", tb.EngineID, world.NewSchema(SceneTypes).LookupOp)
	if _, err := tb.Bus.AddController(ctx, opc, nil); err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(tb.Engine, true)
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateSceneOp{ObjectKey: "scene/fg", Name: "Lab", Timestamp: timestamppb.Now()}, ""); err != nil {
		t.Fatalf("create scene: %v", err)
	}

	// Put a Flowgraph layer, then replace it in place with another Flowgraph key.
	put := func(key string) error {
		_, _, err := ws.ApplyWorldOp(ctx, &PutSceneLayerOp{
			ObjectKey: "scene/fg",
			Layer: &SceneLayer{
				Id:   "flowgraph",
				Body: &SceneLayer_Flowgraph{Flowgraph: &FlowgraphLayer{FlowgraphKey: key}},
			},
		}, "")
		return err
	}
	if err := put("flowgraph/lab"); err != nil {
		t.Fatalf("put flowgraph layer: %v", err)
	}
	if err := put("flowgraph/rover"); err != nil {
		t.Fatalf("replace flowgraph layer: %v", err)
	}

	// Read the Scene back and verify only the updated Flowgraph layer is stored.
	obj, _, err := ws.GetObject(ctx, "scene/fg")
	if err != nil {
		t.Fatal(err)
	}
	var scene *Scene
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		scene, err = UnmarshalScene(ctx, bcs)
		return err
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if len(scene.GetLayers()) != 1 || scene.GetLayers()[0].GetFlowgraph().GetFlowgraphKey() != "flowgraph/rover" {
		t.Fatalf("layers = %v, want single flowgraph/rover", scene.GetLayers())
	}

	// Refuse an empty Flowgraph key and refuse pinning a Flowgraph layer.
	if err := put(""); err == nil {
		t.Fatal("empty flowgraph key accepted")
	}
	pinOp := &PinGraphNodeOp{ObjectKey: "scene/fg", LayerId: "flowgraph", NodeKey: "n1", Position: &Vec3{}}
	if _, _, err := ws.ApplyWorldOp(ctx, pinOp, ""); err == nil {
		t.Fatal("pin on flowgraph layer accepted")
	}
}

// TestAnchorAccuracyAndSource checks recording anchor accuracy and source,
// validation of invalid values, and that an older anchor encoded without
// accuracy or source decodes as unknown.
func TestAnchorAccuracyAndSource(t *testing.T) {
	// Start a World with the Scene operations and create a Scene.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-anchor-meta", tb.EngineID, world.NewSchema(SceneTypes).LookupOp)
	if _, err := tb.Bus.AddController(ctx, opc, nil); err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(tb.Engine, true)
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateSceneOp{ObjectKey: "scene/geo", Name: "Site", Timestamp: timestamppb.Now()}, ""); err != nil {
		t.Fatalf("create scene: %v", err)
	}
	root := RootFrameKey("scene/geo")

	// Store a measured anchor with explicit accuracy and verify readback.
	acc := 0.25
	measured := &GeodeticAnchor{
		Latitude:       37.7749,
		Longitude:      -122.4194,
		Height:         12.5,
		Heading:        90,
		AccuracyMeters: &acc,
		Source:         GeodeticAnchorSource_GEODETIC_ANCHOR_SOURCE_MEASURED,
	}
	if _, _, err := ws.ApplyWorldOp(ctx, &AnchorSpatialFrameOp{FrameKey: root, Anchor: measured}, ""); err != nil {
		t.Fatalf("anchor measured: %v", err)
	}
	frame, err := ReadSpatialFrame(ctx, ws, root)
	if err != nil {
		t.Fatal(err)
	}
	if got := frame.GetAnchor(); !got.AccuracyKnown() || got.GetAccuracyMeters() != 0.25 || got.GetSource() != GeodeticAnchorSource_GEODETIC_ANCHOR_SOURCE_MEASURED || got.GetSource().Label() != "measured" {
		t.Fatalf("measured anchor = %v", got)
	}

	// Store a typed anchor and verify readback.
	typedAcc := 15.0
	typed := &GeodeticAnchor{
		Latitude:       37.7749,
		Longitude:      -122.4194,
		Height:         12.5,
		Heading:        90,
		AccuracyMeters: &typedAcc,
		Source:         GeodeticAnchorSource_GEODETIC_ANCHOR_SOURCE_TYPED,
	}
	if _, _, err := ws.ApplyWorldOp(ctx, &AnchorSpatialFrameOp{FrameKey: root, Anchor: typed}, ""); err != nil {
		t.Fatalf("anchor typed: %v", err)
	}
	frame, err = ReadSpatialFrame(ctx, ws, root)
	if err != nil {
		t.Fatal(err)
	}
	if got := frame.GetAnchor(); !got.AccuracyKnown() || got.GetAccuracyMeters() != 15 || got.GetSource().Label() != "typed" {
		t.Fatalf("typed anchor = %v", got)
	}

	// Decode an old anchor carrying only fields 1..4; both accuracy and source read as unknown.
	old := &GeodeticAnchor{Latitude: 37.7749, Longitude: -122.4194, Height: 12.5, Heading: 90}
	raw, err := old.MarshalVT()
	if err != nil {
		t.Fatalf("marshal old anchor: %v", err)
	}
	decoded := &GeodeticAnchor{}
	if err := decoded.UnmarshalVT(raw); err != nil {
		t.Fatalf("unmarshal old anchor: %v", err)
	}
	if decoded.AccuracyKnown() || decoded.AccuracyMeters != nil {
		t.Fatalf("old anchor accuracy = %v, want unknown", decoded.AccuracyMeters)
	}
	if decoded.GetSource() != GeodeticAnchorSource_GEODETIC_ANCHOR_SOURCE_UNKNOWN || decoded.GetSource().Label() != "unknown" {
		t.Fatalf("old anchor source = %v (%q), want unknown", decoded.GetSource(), decoded.GetSource().Label())
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("old anchor validate: %v", err)
	}

	// Refuse invalid accuracy values and invalid source enum values.
	zero, neg, nan, inf := 0.0, -1.5, math.NaN(), math.Inf(1)
	for name, bad := range map[string]*GeodeticAnchor{
		"zero accuracy":     {Latitude: 1, Longitude: 2, AccuracyMeters: &zero},
		"negative accuracy": {Latitude: 1, Longitude: 2, AccuracyMeters: &neg},
		"nan accuracy":      {Latitude: 1, Longitude: 2, AccuracyMeters: &nan},
		"inf accuracy":      {Latitude: 1, Longitude: 2, AccuracyMeters: &inf},
		"unknown enum":      {Latitude: 1, Longitude: 2, Source: GeodeticAnchorSource(99)},
	} {
		if _, _, err := ws.ApplyWorldOp(ctx, &AnchorSpatialFrameOp{FrameKey: root, Anchor: bad}, ""); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

// TestResolveFrameInReferenceReadOnlyAndControlBytes verifies resolving one
// tracked frame into two different Scene reference frames leaves World state
// untouched and enforces pre-trim raw control-byte checks on LivePose and keys.
func TestResolveFrameInReferenceReadOnlyAndControlBytes(t *testing.T) {
	// Start a World with Scene ops and create two Scenes with distinct roots.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-scene-ref", tb.EngineID, world.NewSchema(SceneTypes).LookupOp)
	if _, err := tb.Bus.AddController(ctx, opc, nil); err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(tb.Engine, true)
	now := timestamppb.Now()
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateSceneOp{ObjectKey: "scene/lab", Name: "Lab", Timestamp: now}, ""); err != nil {
		t.Fatalf("create scene lab: %v", err)
	}
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateSceneOp{ObjectKey: "scene/other", Name: "Other", Timestamp: now}, ""); err != nil {
		t.Fatalf("create scene other: %v", err)
	}

	// Place frame/bench offset (10, 0, 0) under scene/lab/root and frame/rover under frame/bench.
	labRoot := RootFrameKey("scene/lab")
	otherRoot := RootFrameKey("scene/other")
	if _, _, err := ws.ApplyWorldOp(ctx, &PlaceSpatialFrameOp{
		FrameKey:  "frame/bench",
		ParentKey: labRoot,
		Transform: &Transform{Position: &Vec3{X: 10, Y: 0, Z: 0}, Orientation: &Quat{W: 1}, Scale: 1},
		Timestamp: now,
	}, ""); err != nil {
		t.Fatalf("place bench: %v", err)
	}
	if _, _, err := ws.ApplyWorldOp(ctx, &PlaceSpatialFrameOp{
		FrameKey:  "frame/rover",
		ParentKey: "frame/bench",
		Transform: &Transform{Position: &Vec3{X: 1, Y: 2, Z: 0}, Orientation: &Quat{W: 1}, Scale: 1},
		LivePose:  &LivePose{FlowgraphKey: "fg/lab", NodeId: "tracker", Port: "poses"},
		Timestamp: now,
	}, ""); err != nil {
		t.Fatalf("place rover: %v", err)
	}

	// Capture the World seqno before read-only reference resolution.
	beforeSeqno, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("get seqno before: %v", err)
	}

	// Resolve frame/rover and its parent into both scene/lab/root and frame/bench.
	parentInLab, err := ResolveParentInReference(ctx, ws, "frame/rover", labRoot)
	if err != nil {
		t.Fatalf("resolve parent in lab: %v", err)
	}
	parentInBench, err := ResolveParentInReference(ctx, ws, "frame/rover", "frame/bench")
	if err != nil {
		t.Fatalf("resolve parent in bench: %v", err)
	}
	if math.Abs(parentInLab.GetPosition().GetX()-10) > 1e-9 || math.Abs(parentInBench.GetPosition().GetX()) > 1e-9 {
		t.Fatalf("parent offsets: lab=%v bench=%v", parentInLab.GetPosition(), parentInBench.GetPosition())
	}
	inLab, err := ResolveFrameInReference(ctx, ws, "frame/rover", labRoot)
	if err != nil {
		t.Fatalf("resolve frame in lab: %v", err)
	}
	inBench, err := ResolveFrameInReference(ctx, ws, "frame/rover", "frame/bench")
	if err != nil {
		t.Fatalf("resolve frame in bench: %v", err)
	}
	if math.Abs(inLab.ToRoot.GetPosition().GetX()-11) > 1e-9 || math.Abs(inBench.ToRoot.GetPosition().GetX()-1) > 1e-9 {
		t.Fatalf("frame positions: lab=%v bench=%v", inLab.ToRoot.GetPosition(), inBench.ToRoot.GetPosition())
	}
	if _, err := ResolveFrameInReference(ctx, ws, "frame/rover", otherRoot); err == nil {
		t.Fatal("expected error for disconnected frame trees")
	}
	if _, err := ResolveParentInReference(ctx, ws, "frame/nonexistent", "frame/nonexistent"); err == nil {
		t.Fatal("expected error for nonexistent frame when frameKey == referenceFrameKey")
	}

	// Confirm read-only opens left World state completely unmutated.
	afterSeqno, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("get seqno after: %v", err)
	}
	if afterSeqno != beforeSeqno {
		t.Fatalf("read-only resolution mutated World seqno: before=%d after=%d", beforeSeqno, afterSeqno)
	}

	// Enforce pre-trim raw control-byte checks on LivePose and reference keys.
	for _, bad := range []string{"\nfg/lab", "fg/lab\n", "fg\x00lab", "fg\x1blab", "fg\x7flab"} {
		if err := (&LivePose{FlowgraphKey: bad, NodeId: "tracker", Port: "poses"}).Validate(); err == nil {
			t.Fatalf("expected LivePose control-byte error for %q", bad)
		}
		if _, err := ResolveFrameInReference(ctx, ws, bad, labRoot); err == nil {
			t.Fatalf("expected ResolveFrameInReference control-byte error for %q", bad)
		}
		if _, err := ResolveParentInReference(ctx, ws, "frame/rover", bad); err == nil {
			t.Fatalf("expected ResolveParentInReference control-byte error for %q", bad)
		}
	}
}
