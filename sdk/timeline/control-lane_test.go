package s4wave_timeline

import (
	"math"
	"testing"

	"gotest.tools/v3/assert"
)

// rampClip builds a control clip ramping linearly from v0 to v1 over 1 s.
func rampClip(lane *ControlLane, v0, v1 float64) *ControlClip {
	return &ControlClip{
		Channel: "ramp",
		Lane:    lane,
		Keyframes: []*ControlKeyframe{
			{OffsetNs: 0, Value: v0, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
			{OffsetNs: 1e9, Value: v1, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
		},
	}
}

// TestControlLaneValidate verifies DMX, MIDI, and OSC lane validation and the
// normalized value range on DMX and MIDI lanes.
func TestControlLaneValidate(t *testing.T) {
	// Accept well-formed lanes of each protocol.
	dmx := &ControlLane{Target: &ControlLane_Dmx{Dmx: &DmxLane{Universe: 1, Address: 511, Fine: true}}}
	midi := &ControlLane{Target: &ControlLane_Midi{Midi: &MidiLane{Channel: 16, Kind: MidiMessageKind_MIDI_MESSAGE_KIND_CONTROL_CHANGE, Number: 127}}}
	osc := &ControlLane{Target: &ControlLane_Osc{Osc: &OscLane{Address: "/mixer/fader/1"}}}
	for _, lane := range []*ControlLane{dmx, midi, osc} {
		assert.NilError(t, rampClip(lane, 0, 1).Validate())
	}

	// Reject out-of-range DMX, MIDI, and OSC targets and an empty lane.
	for _, lane := range []*ControlLane{
		{},
		{Target: &ControlLane_Dmx{Dmx: &DmxLane{Universe: 0, Address: 1}}},
		{Target: &ControlLane_Dmx{Dmx: &DmxLane{Universe: 64000, Address: 1}}},
		{Target: &ControlLane_Dmx{Dmx: &DmxLane{Universe: 1, Address: 512, Fine: true}}},
		{Target: &ControlLane_Dmx{Dmx: &DmxLane{Universe: 1, Address: math.MaxUint32, Fine: true}}},
		{Target: &ControlLane_Midi{Midi: &MidiLane{Channel: 0, Kind: MidiMessageKind_MIDI_MESSAGE_KIND_NOTE}}},
		{Target: &ControlLane_Midi{Midi: &MidiLane{Channel: 1}}},
		{Target: &ControlLane_Midi{Midi: &MidiLane{Channel: 1, Kind: MidiMessageKind_MIDI_MESSAGE_KIND_NOTE, Number: 128}}},
		{Target: &ControlLane_Osc{Osc: &OscLane{Address: "fader"}}},
		{Target: &ControlLane_Osc{Osc: &OscLane{Address: "/a b"}}},
	} {
		assert.Assert(t, rampClip(lane, 0, 1).Validate() != nil, "lane %v", lane)
	}

	// Require normalized values on DMX and MIDI lanes but not on OSC lanes.
	assert.Assert(t, rampClip(dmx, 0, 1.5).Validate() != nil)
	assert.Assert(t, rampClip(midi, -0.1, 1).Validate() != nil)
	assert.NilError(t, rampClip(osc, -20, 300).Validate())
}

// TestEvaluateControlTrack verifies control clip interpolation, end holds,
// clip coverage, and muting.
func TestEvaluateControlTrack(t *testing.T) {
	// Evaluate a linear segment and its end hold.
	clip := rampClip(nil, 0.2, 0.6)
	v, ok := clip.Evaluate(5e8)
	assert.Assert(t, ok)
	assert.Assert(t, v > 0.399 && v < 0.401)
	v, _ = clip.Evaluate(2e9)
	assert.Equal(t, v, 0.6)

	// Hold a step segment and ease a cubic Bezier segment.
	clip.Keyframes[0].Interpolation = CurveInterpolation_CURVE_INTERPOLATION_STEP
	v, _ = clip.Evaluate(9e8)
	assert.Equal(t, v, 0.2)
	clip.Keyframes[0].Interpolation = CurveInterpolation_CURVE_INTERPOLATION_CUBIC_BEZIER
	v, _ = clip.Evaluate(25e7)
	assert.Assert(t, v > 0.2 && v < 0.3, "eased value %v", v)

	// Sample only the clips covering the playhead on an unmuted control track.
	trk := &Track{
		Id:   "ctl",
		Kind: TrackKind_TRACK_KIND_CONTROL,
		Clips: []*Clip{
			{Id: "a", StartNs: 0, DurationNs: 1e9, Body: &Clip_Control{Control: rampClip(nil, 0, 1)}},
			{Id: "b", StartNs: 2e9, DurationNs: 1e9, Body: &Clip_Control{Control: rampClip(nil, 1, 0)}},
		},
	}
	samples := EvaluateControlTrack(trk, 25e8)
	assert.Equal(t, len(samples), 1)
	assert.Equal(t, samples[0].ClipID, "b")
	assert.Assert(t, samples[0].Value > 0.499 && samples[0].Value < 0.501)
	assert.Equal(t, len(EvaluateControlTrack(trk, 15e8)), 0)

	// Return nothing for a muted track.
	trk.Muted = true
	assert.Assert(t, EvaluateControlTrack(trk, 5e8) == nil)
}
