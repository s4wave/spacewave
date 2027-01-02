package s4wave_timeline_controllane

import (
	"bytes"
	"math"
	"testing"

	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_sacn "github.com/s4wave/spacewave/sdk/timeline/sacn"
	"gotest.tools/v3/assert"
)

// laneTrack builds a control track with one 1 s linear clip on lane.
func laneTrack(id string, lane *s4wave_timeline.ControlLane, v0, v1 float64) *s4wave_timeline.Track {
	return &s4wave_timeline.Track{
		Id:   id,
		Kind: s4wave_timeline.TrackKind_TRACK_KIND_CONTROL,
		Clips: []*s4wave_timeline.Clip{{
			Id:         id + "-clip",
			DurationNs: 1e9,
			Body: &s4wave_timeline.Clip_Control{Control: &s4wave_timeline.ControlClip{
				Channel: id,
				Lane:    lane,
				Keyframes: []*s4wave_timeline.ControlKeyframe{
					{OffsetNs: 0, Value: v0},
					{OffsetNs: 1e9, Value: v1},
				},
			}},
		}},
	}
}

// TestEncodeDMX verifies 8-bit and 16-bit DMX slot encoding.
func TestEncodeDMX(t *testing.T) {
	// Write an 8-bit level and a 16-bit coarse and fine pair.
	slots := make([]byte, s4wave_timeline.DMXUniverseSize)
	WriteDMX(&s4wave_timeline.DmxLane{Universe: 1, Address: 1}, 0.5, slots)
	WriteDMX(&s4wave_timeline.DmxLane{Universe: 1, Address: 10, Fine: true}, 0.5, slots)
	WriteDMX(&s4wave_timeline.DmxLane{Universe: 1, Address: 512}, 2, slots)
	assert.Equal(t, slots[0], byte(128))
	assert.Equal(t, slots[9], byte(0x80))
	assert.Equal(t, slots[10], byte(0x00))
	assert.Equal(t, slots[511], byte(255))
}

// TestEncodeMIDI verifies MIDI control change, note, pitch bend, program
// change, and channel pressure encoding.
func TestEncodeMIDI(t *testing.T) {
	// Encode each message kind on MIDI channel 3.
	lane := func(kind s4wave_timeline.MidiMessageKind, num uint32) *s4wave_timeline.MidiLane {
		return &s4wave_timeline.MidiLane{Channel: 3, Kind: kind, Number: num}
	}
	assert.DeepEqual(t, EncodeMIDI(lane(s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_CONTROL_CHANGE, 7), 1), []byte{0xb2, 7, 127})
	assert.DeepEqual(t, EncodeMIDI(lane(s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_NOTE, 60), 0.5), []byte{0x92, 60, 64})
	assert.DeepEqual(t, EncodeMIDI(lane(s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_NOTE, 60), 0), []byte{0x82, 60, 0})
	assert.DeepEqual(t, EncodeMIDI(lane(s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_PITCH_BEND, 0), 0.5), []byte{0xe2, 0x00, 0x40})
	assert.DeepEqual(t, EncodeMIDI(lane(s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_PROGRAM_CHANGE, 0), 1), []byte{0xc2, 127})
	assert.DeepEqual(t, EncodeMIDI(lane(s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_CHANNEL_PRESSURE, 0), 0), []byte{0xd2, 0})
}

// TestEncodeOSC verifies OSC float and int message encoding and decoding.
func TestEncodeOSC(t *testing.T) {
	// Encode a float message and check its padded layout.
	msg := EncodeOSC(&s4wave_timeline.OscLane{Address: "/fx/mix"}, 0.25)
	assert.Equal(t, len(msg)%4, 0)
	assert.Assert(t, bytes.HasPrefix(msg, []byte("/fx/mix\x00,f\x00\x00")))
	addr, v, err := DecodeOSC(msg)
	assert.NilError(t, err)
	assert.Equal(t, addr, "/fx/mix")
	assert.Equal(t, v, 0.25)

	// Round-trip an int message and reject a truncated one.
	msg = EncodeOSC(&s4wave_timeline.OscLane{Address: "/scene", ArgType: s4wave_timeline.OscArgType_OSC_ARG_TYPE_INT32}, -3.4)
	addr, v, err = DecodeOSC(msg)
	assert.NilError(t, err)
	assert.Equal(t, addr, "/scene")
	assert.Equal(t, v, -3.0)
	_, _, err = DecodeOSC(msg[:len(msg)-1])
	assert.Assert(t, err != nil)

	// Clamp an int value that no int32 holds, which an OSC lane may author.
	for value, want := range map[float64]float64{3e9: math.MaxInt32, -3e9: math.MinInt32} {
		msg = EncodeOSC(&s4wave_timeline.OscLane{Address: "/scene", ArgType: s4wave_timeline.OscArgType_OSC_ARG_TYPE_INT32}, value)
		_, v, err = DecodeOSC(msg)
		assert.NilError(t, err)
		assert.Equal(t, v, want)
	}
}

// TestPlayerEmitsLaneFrames evaluates DMX, MIDI, and OSC lanes on a Timeline
// and verifies the Player sends every DMX universe on each frame but MIDI and
// OSC messages only when they change.
func TestPlayerEmitsLaneFrames(t *testing.T) {
	// Author one DMX, MIDI, and OSC lane, plus an abstract curve without one.
	tl := &s4wave_timeline.Timeline{Name: "lanes", Timebase: &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1}, Tracks: []*s4wave_timeline.Track{
		laneTrack("dim", &s4wave_timeline.ControlLane{Target: &s4wave_timeline.ControlLane_Dmx{Dmx: &s4wave_timeline.DmxLane{Universe: 4, Address: 1, Fine: true}}}, 0, 1),
		laneTrack("cc", &s4wave_timeline.ControlLane{Target: &s4wave_timeline.ControlLane_Midi{Midi: &s4wave_timeline.MidiLane{Channel: 1, Kind: s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_CONTROL_CHANGE, Number: 1}}}, 0.5, 0.5),
		laneTrack("osc", &s4wave_timeline.ControlLane{Target: &s4wave_timeline.ControlLane_Osc{Osc: &s4wave_timeline.OscLane{Address: "/fx"}}}, 0, 10),
		laneTrack("abstract", nil, 0, 1),
	}}
	assert.NilError(t, tl.Validate())

	// Evaluate the lanes at the clip midpoint.
	frame := EvaluateFrame(tl, 5e8)
	assert.DeepEqual(t, frame.Universes(), []uint16{4})
	assert.DeepEqual(t, frame.DMX[4][:2], []byte{0x80, 0x00})
	assert.DeepEqual(t, frame.MIDI[0].Data, []byte{0xb0, 1, 64})
	_, oscV, err := DecodeOSC(frame.OSC[0].Data)
	assert.NilError(t, err)
	assert.Equal(t, oscV, 5.0)

	// Emit two frames through sACN loopback, MIDI, and OSC outputs.
	lb := s4wave_timeline_sacn.NewLoopbackTransport(4)
	snd, err := s4wave_timeline_sacn.NewSender(lb, [16]byte{1}, "", 0)
	assert.NilError(t, err)
	var midi, osc bytes.Buffer
	player := NewPlayer(snd, &midi, &osc)
	assert.NilError(t, player.Emit(t.Context(), frame))
	assert.NilError(t, player.Emit(t.Context(), EvaluateFrame(tl, 75e7)))

	// Check that both DMX frames and only the changed OSC message were sent.
	assert.Equal(t, len(lb.Packets()), 2)
	assert.Equal(t, midi.Len(), 3)
	assert.Equal(t, osc.Len(), 2*len(frame.OSC[0].Data))
}
