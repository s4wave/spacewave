package s4wave_timeline_controllane

import (
	"maps"
	"slices"

	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// LaneMessage is one encoded MIDI or OSC message produced by a lane clip.
type LaneMessage struct {
	// TrackID is the producing track's ID.
	TrackID string
	// ClipID is the producing clip's ID.
	ClipID string
	// Data is the encoded message.
	Data []byte
}

// Frame is the device-native output of every raw Control lane on a Timeline
// at one timeline position.
type Frame struct {
	// DMX maps each touched sACN universe to its 512 DMX512 slots.
	DMX map[uint16][]byte
	// MIDI holds MIDI channel messages in track and clip order.
	MIDI []LaneMessage
	// OSC holds OSC messages in track and clip order.
	OSC []LaneMessage
}

// EvaluateFrame evaluates every unmuted control track's raw lanes on tl at
// timeNs. Abstract control clips without a lane are skipped. Where DMX lanes
// overlap, the later track and clip win.
func EvaluateFrame(tl *s4wave_timeline.Timeline, timeNs uint64) *Frame {
	frame := &Frame{DMX: make(map[uint16][]byte)}
	for _, trk := range tl.GetTracks() {
		for _, sample := range s4wave_timeline.EvaluateControlTrack(trk, timeNs) {
			frame.add(trk.GetId(), sample)
		}
	}
	return frame
}

// add writes one evaluated lane sample into the frame.
func (f *Frame) add(trackID string, sample s4wave_timeline.ControlSample) {
	// Write DMX lanes into their universe's slots.
	lane := sample.Lane
	if dmx := lane.GetDmx(); dmx != nil {
		univ := uint16(dmx.GetUniverse()) //nolint:gosec // lane validation caps the universe at 63999.
		slots := f.DMX[univ]
		if slots == nil {
			slots = make([]byte, s4wave_timeline.DMXUniverseSize)
			f.DMX[univ] = slots
		}
		WriteDMX(dmx, sample.Value, slots)
		return
	}

	// Encode MIDI and OSC lanes as messages.
	if midi := lane.GetMidi(); midi != nil {
		f.MIDI = append(f.MIDI, LaneMessage{TrackID: trackID, ClipID: sample.ClipID, Data: EncodeMIDI(midi, sample.Value)})
	}
	if osc := lane.GetOsc(); osc != nil {
		f.OSC = append(f.OSC, LaneMessage{TrackID: trackID, ClipID: sample.ClipID, Data: EncodeOSC(osc, sample.Value)})
	}
}

// Universes returns the frame's DMX universe numbers in ascending order.
func (f *Frame) Universes() []uint16 {
	return slices.Sorted(maps.Keys(f.DMX))
}
