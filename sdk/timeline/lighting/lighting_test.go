package s4wave_timeline_lighting

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// randomQuat returns a uniformly distributed unit quaternion from rng.
func randomQuat(rng *rand.Rand) s4wave_timeline_safety.Quat {
	return s4wave_timeline_safety.Quat{
		X: rng.NormFloat64(), Y: rng.NormFloat64(), Z: rng.NormFloat64(), W: rng.NormFloat64(),
	}.Normalize()
}

// TestAimSolvesBeamDirection verifies that the pan and tilt Aim solves point
// BeamDirection at the target for arbitrary fixture poses.
func TestAimSolvesBeamDirection(t *testing.T) {
	// Check the documented rest direction and axis conventions.
	id := s4wave_timeline_safety.IdentityQuat()
	assert.Assert(t, BeamDirection(id, 0, 0).Distance(s4wave_timeline_safety.Vec3{Z: -1}) < 1e-12)
	assert.Assert(t, BeamDirection(id, 90, 0).Distance(s4wave_timeline_safety.Vec3{X: -1}) < 1e-12)
	assert.Assert(t, BeamDirection(id, 0, 90).Distance(s4wave_timeline_safety.Vec3{Y: 1}) < 1e-12)

	// Aim random fixtures at random targets and trace the beam back.
	rng := rand.New(rand.NewPCG(1, 2))
	for range 1000 {
		pos := s4wave_timeline_safety.Vec3{X: rng.Float64()*10 - 5, Y: rng.Float64() * 6, Z: rng.Float64()*10 - 5}
		target := s4wave_timeline_safety.Vec3{X: rng.Float64()*10 - 5, Y: rng.Float64() * 6, Z: rng.Float64()*10 - 5}
		orient := randomQuat(rng)
		pan, tilt := Aim(pos, orient, target)
		assert.Assert(t, pan >= -180 && pan <= 180 && tilt >= -90 && tilt <= 90)
		assert.Assert(t, RayDistance(pos, BeamDirection(orient, pan, tilt), target) < 1e-9)
	}
}

// TestProfileEncodeDecode verifies 16-bit pan and tilt and 8-bit dimmer and
// color slots of the default moving-head profile.
func TestProfileEncodeDecode(t *testing.T) {
	// Encode a state into the default 8-slot footprint.
	prof := DefaultFixtureProfile()
	assert.NilError(t, prof.Validate())
	assert.Equal(t, prof.Footprint(), 8)
	slots := make([]byte, 8)
	st := FixtureState{PanDeg: -135.3, TiltDeg: 44.1, Dimmer: 0.5, R: 1, G: 0.25}
	prof.Encode(slots, st)
	assert.Equal(t, slots[4], byte(128))
	assert.Equal(t, slots[5], byte(255))

	// Decode within one 16-bit step of pan and tilt.
	got := prof.Decode(slots)
	assert.Assert(t, math.Abs(got.PanDeg-st.PanDeg) <= 540.0/65535)
	assert.Assert(t, math.Abs(got.TiltDeg-st.TiltDeg) <= 270.0/65535)
	assert.Assert(t, math.Abs(got.G-st.G) <= 1.0/255)

	// Clamp angles outside the travel to its ends.
	prof.Encode(slots, FixtureState{PanDeg: 400, TiltDeg: -400})
	assert.DeepEqual(t, slots[:4], []byte{0xff, 0xff, 0, 0})
}

// TestPatchValidate verifies fixture patch placement checks.
func TestPatchValidate(t *testing.T) {
	// Accept a fixture that ends on the last slot.
	ok := &FixturePatch{FrameKey: "frame/f", TrackId: "orb", Universe: 1, Address: 505}
	assert.NilError(t, (&Patch{Fixtures: []*FixturePatch{ok}}).Validate())

	// Reject missing identities, overflowing slots, and bad color or intensity.
	for _, f := range []*FixturePatch{
		{TrackId: "orb", Universe: 1, Address: 1},
		{FrameKey: "frame/f", Universe: 1, Address: 1},
		{FrameKey: "frame/f", TrackId: "orb", Universe: 0, Address: 1},
		{FrameKey: "frame/f", TrackId: "orb", Universe: 1, Address: 506},
		{FrameKey: "frame/f", TrackId: "orb", Universe: 1, Address: 1, Color: &s4wave_timeline.ColorRGB{R: 2}},
		{FrameKey: "frame/f", TrackId: "orb", Universe: 1, Address: 1, Intensity: 1.5},
	} {
		assert.Assert(t, f.Validate() != nil, "fixture %v", f)
	}
}

// TestSpatialLightingNodeTypeCompile verifies the spatial-lighting ports and
// Config compilation from a protobuf JSON patch.
func TestSpatialLightingNodeTypeCompile(t *testing.T) {
	// Check the clock and poses input ports.
	var nt NodeType
	ports := nt.GetPorts()
	assert.Equal(t, len(ports), 2)
	assert.Equal(t, ports[0].GetTypeId(), s4wave_flowgraph.ClockTrackPortTypeID)
	assert.Equal(t, ports[1].GetTypeId(), s4wave_flowgraph.PoseTrackPortTypeID)

	// Encode a two-fixture patch as protobuf JSON.
	patch := &Patch{Fixtures: []*FixturePatch{
		{FrameKey: "frame/spot-1", TrackId: "orb", Universe: 1, Address: 1},
		{FrameKey: "frame/spot-2", TrackId: "orb", Universe: 2, Address: 9, Intensity: 0.5},
	}}
	patchJSON, err := patch.MarshalJSON()
	assert.NilError(t, err)

	// Place the node on a device with the patch and sACN output parameters.
	dev, err := peer.NewPeer(nil)
	assert.NilError(t, err)
	placed := &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID:     "engine-1",
		FlowgraphKey: "flowgraph/show",
		NodeID:       "lights",
		DevicePeerID: dev.GetPeerID().String(),
		Node: &s4wave_flowgraph.FlowgraphNode{
			TypeId:    NodeTypeID,
			ObjectKey: "timeline/show",
			Parameters: map[string]string{
				ParamPatch:       string(patchJSON),
				ParamDestination: "127.0.0.1:5568",
				ParamPriority:    "120",
			},
		},
	}
	configs, err := nt.Compile(t.Context(), placed)
	assert.NilError(t, err)
	conf := configs[NodeTypeID].(*Config)

	// Verify the compiled patch, output settings, and defaults.
	assert.Equal(t, conf.GetConfigID(), ConfigID)
	assert.Assert(t, conf.GetPatch().EqualVT(patch))
	assert.Equal(t, conf.GetPriority(), uint32(120))
	assert.Equal(t, conf.RefreshInterval(), DefaultRefreshInterval)

	// Reject an out-of-range priority.
	placed.Node.Parameters[ParamPriority] = "201"
	_, err = nt.Compile(t.Context(), placed)
	assert.Assert(t, err != nil)
}
