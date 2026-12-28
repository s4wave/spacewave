package s4wave_timeline_lighting

import s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"

// FixtureOutput is one fixture's solved output for a frame.
type FixtureOutput struct {
	// FrameKey is the fixture's SpatialFrame key.
	FrameKey string
	// Universe is the fixture's sACN universe.
	Universe uint16
	// Address is the fixture's 1-based start slot.
	Address uint32
	// Position is the fixture's world position.
	Position s4wave_timeline_safety.Vec3
	// Orientation is the fixture's world orientation.
	Orientation s4wave_timeline_safety.Quat
	// Target is the evaluated cue position the fixture aims at.
	Target s4wave_timeline_safety.Vec3
	// HasTarget reports whether the followed track had a position.
	HasTarget bool
	// Coverage is the largest share of the target a surface renders.
	Coverage float64
	// State is the solved attribute state.
	State FixtureState
}
