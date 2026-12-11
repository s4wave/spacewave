package s4wave_timeline_displaywall

import (
	"math"
	"testing"

	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// testGeometry is a 4 m by 2 m wall of 2 by 2 panels at a 2 cm pixel pitch.
func testGeometry() *WallGeometry {
	return &WallGeometry{WidthM: 4, HeightM: 2, TileCols: 2, TileRows: 2, TileWidthPx: 100, TileHeightPx: 50}
}

// testPlacement faces the wall along world +X, centered at (1, 2, -3).
func testPlacement() *s4wave_scene.Transform {
	return &s4wave_scene.Transform{
		Position:    &s4wave_scene.Vec3{X: 1, Y: 2, Z: -3},
		Orientation: &s4wave_scene.Quat{Y: math.Sqrt2 / 2, W: math.Sqrt2 / 2},
		Scale:       1,
	}
}

// TestWallZeroBezelSeams verifies that pixel centers round-trip through
// Locate and keep a uniform pitch across panel seams.
func TestWallZeroBezelSeams(t *testing.T) {
	// Place the rotated wall and check its canvas size.
	wall, err := NewWall(testGeometry(), testPlacement())
	assert.NilError(t, err)
	assert.Equal(t, wall.Bounds().Dx(), 200)
	assert.Equal(t, wall.Bounds().Dy(), 100)

	// Round-trip every pixel center through Locate on the wall plane.
	for y := range 100 {
		for x := range 200 {
			hit := wall.Locate(wall.PixelCenter(x, y))
			assert.Assert(t, hit.Inside)
			assert.Assert(t, math.Abs(hit.X-float64(x)-0.5) < 1e-9 && math.Abs(hit.Y-float64(y)-0.5) < 1e-9)
			assert.Assert(t, math.Abs(hit.DepthM) < 1e-9)
			assert.Assert(t, (image2Tile(x, y)) == hit.Tile)
		}
	}

	// Keep one pitch between neighbors across the vertical and horizontal seams.
	pitch := wall.PixelCenter(98, 10).Distance(wall.PixelCenter(99, 10))
	assert.Assert(t, math.Abs(pitch-0.02) < 1e-9)
	assert.Assert(t, math.Abs(wall.PixelCenter(99, 10).Distance(wall.PixelCenter(100, 10))-pitch) < 1e-9)
	assert.Assert(t, math.Abs(wall.PixelCenter(10, 49).Distance(wall.PixelCenter(10, 50))-pitch) < 1e-9)

	// Report the panel-local pixel on each side of the seam.
	right := wall.Locate(wall.PixelCenter(100, 50))
	assert.Equal(t, right.Tile, 3)
	assert.Equal(t, right.TileX, 0)
	assert.Equal(t, right.TileY, 0)
	assert.Equal(t, wall.TileBounds(3).Min.X, 100)
}

// image2Tile returns the row-major panel index of canvas pixel x, y on the
// 2 by 2 test wall.
func image2Tile(x, y int) int {
	return (y/50)*2 + x/100
}

// TestWallCoverage verifies the wall's handoff falloff off its plane and
// beyond its edges.
func TestWallCoverage(t *testing.T) {
	// Fully cover points on the active area.
	wall, err := NewWall(testGeometry(), nil)
	assert.NilError(t, err)
	assert.Equal(t, wall.Coverage(s4wave_timeline_safety.Vec3{X: 1.5, Y: -0.5}), 1.0)

	// Fall off monotonically in front of the wall and past its edge.
	prev := 1.0
	for i := 1; i < 10; i++ {
		z := float64(i) * 0.05
		c := wall.Coverage(s4wave_timeline_safety.Vec3{Z: z})
		assert.Assert(t, c < prev && c > 0, "coverage %v at %v", c, z)
		prev = c
	}
	assert.Equal(t, wall.Coverage(s4wave_timeline_safety.Vec3{Z: DefaultHandoffDepthM}), 0.0)
	assert.Equal(t, wall.Coverage(s4wave_timeline_safety.Vec3{X: 2.25}), wall.Coverage(s4wave_timeline_safety.Vec3{Z: 0.25}))
}

// sweepTimeline builds a Timeline with one spatial track sweeping along the
// wall plane from x = -1 m to x = 1 m over 1 s.
func sweepTimeline() *s4wave_timeline.Timeline {
	kf := func(offsetNs uint64, x float64) *s4wave_timeline.MotionKeyframe3D {
		return &s4wave_timeline.MotionKeyframe3D{
			OffsetNs:      offsetNs,
			Transform:     &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: x}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
		}
	}
	return &s4wave_timeline.Timeline{Tracks: []*s4wave_timeline.Track{{
		Id:   "orb",
		Kind: s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
		Clips: []*s4wave_timeline.Clip{{
			Id:         "sweep",
			DurationNs: 1e9,
			Body: &s4wave_timeline.Clip_Spatial{Spatial: &s4wave_timeline.SpatialClip{
				FrameKey: "frame/orb",
				Curve:    &s4wave_timeline.MotionCurve3D{Keyframes: []*s4wave_timeline.MotionKeyframe3D{kf(0, -1), kf(1e9, 1)}},
			}},
		}},
	}}}
}

// TestRendererSeamContinuity verifies that a cue rendered across a panel seam
// lights both panels symmetrically and that the field centroid tracks the
// trajectory.
func TestRendererSeamContinuity(t *testing.T) {
	// Build a renderer for a red cue sweeping across the wall.
	wall, err := NewWall(testGeometry(), nil)
	assert.NilError(t, err)
	r, err := NewRenderer(RendererConfig{
		Timeline: sweepTimeline(),
		Wall:     wall,
		Cues:     []*WallCue{{TrackId: "orb", RadiusM: 0.1, Color: &s4wave_timeline.ColorRGB{R: 1}}},
	})
	assert.NilError(t, err)
	canvas := wall.NewCanvas()

	// Render at the seam and compare mirrored pixels on both panels.
	hits := r.RenderAt(canvas, 5e8)
	assert.Equal(t, len(hits), 1)
	assert.Equal(t, hits[0].Coverage, 1.0)
	for dx := range 5 {
		left := canvas.RGBAAt(99-dx, 49)
		right := canvas.RGBAAt(100+dx, 49)
		assert.Equal(t, left, right)
	}
	assert.Assert(t, canvas.RGBAAt(100, 50).R > 200)
	assert.Equal(t, canvas.RGBAAt(100, 50).G, uint8(0))

	// Track the field centroid along the sweep.
	for _, timeNs := range []uint64{25e7, 5e8, 75e7} {
		hits = r.RenderAt(canvas, timeNs)
		var sum, weight float64
		for x := range 200 {
			v := float64(canvas.RGBAAt(x, 50).R)
			sum, weight = sum+v*(float64(x)+0.5), weight+v
		}
		assert.Assert(t, math.Abs(sum/weight-hits[0].Pixel.X) < 0.5, "centroid %v want %v", sum/weight, hits[0].Pixel.X)
	}

	// Keep the canvas dark until the runner reports a showing state.
	_, hits = r.Render(canvas)
	assert.Assert(t, hits == nil)
	r.ApplyClockSample(s4wave_timeline_runner.ClockSyncSample{RunState: s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING, TimelineNs: 5e8})
	timeNs, hits := r.Render(canvas)
	assert.Equal(t, timeNs, uint64(5e8))
	assert.Equal(t, len(hits), 1)
}

// TestDisplayWallNodeTypeCompile verifies the display-wall ports and Config
// compilation from node parameters.
func TestDisplayWallNodeTypeCompile(t *testing.T) {
	// Check the clock and poses input ports.
	var nt NodeType
	ports := nt.GetPorts()
	assert.Equal(t, len(ports), 2)
	assert.Equal(t, ports[0].GetTypeId(), s4wave_flowgraph.ClockTrackPortTypeID)
	assert.Equal(t, ports[1].GetTypeId(), s4wave_flowgraph.PoseTrackPortTypeID)

	// Compile a placed node with wall geometry and cue parameters.
	dev, err := peer.NewPeer(nil)
	assert.NilError(t, err)
	placed := &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID:     "engine-1",
		FlowgraphKey: "flowgraph/show",
		NodeID:       "wall",
		DevicePeerID: dev.GetPeerID().String(),
		Node: &s4wave_flowgraph.FlowgraphNode{
			TypeId:    NodeTypeID,
			ObjectKey: "timeline/show",
			Parameters: map[string]string{
				ParamFrameKey:     "frame/wall",
				ParamWidthM:       "4",
				ParamHeightM:      "2",
				ParamTileCols:     "2",
				ParamTileRows:     "2",
				ParamTileWidthPx:  "100",
				ParamTileHeightPx: "50",
				ParamCues:         "orb, spark",
				ParamCueRadiusM:   "0.3",
			},
		},
	}
	configs, err := nt.Compile(t.Context(), placed)
	assert.NilError(t, err)
	conf := configs[NodeTypeID].(*Config)

	// Verify the compiled geometry, cues, and defaults.
	assert.Equal(t, conf.GetConfigID(), ConfigID)
	assert.Equal(t, conf.GetGeometry().GetTileWidthPx(), uint32(100))
	assert.Equal(t, len(conf.GetCues()), 2)
	assert.Equal(t, conf.GetCues()[1].GetTrackId(), "spark")
	assert.Equal(t, conf.GetCues()[1].GetRadiusM(), 0.3)
	assert.Equal(t, conf.FrameInterval(), DefaultFrameInterval)

	// Reject a node without wall geometry.
	delete(placed.Node.Parameters, ParamWidthM)
	_, err = nt.Compile(t.Context(), placed)
	assert.Assert(t, err != nil)
}
