// Package s4wave_timeline_controllane evaluates raw device-native Control
// lanes on a Timeline (DMX512 slots, MIDI channel messages, and OSC
// messages) beside its abstract 3D Spatial tracks, and emits them on sACN,
// MIDI byte streams, and OSC datagrams.
package s4wave_timeline_controllane

import (
	"encoding/binary"
	"math"

	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// MIDI status nibbles for channel voice messages.
const (
	// midiNoteOff is the note-off status.
	midiNoteOff = 0x80
	// midiNoteOn is the note-on status.
	midiNoteOn = 0x90
	// midiControlChange is the control change status.
	midiControlChange = 0xb0
	// midiProgramChange is the program change status.
	midiProgramChange = 0xc0
	// midiChannelPressure is the channel pressure status.
	midiChannelPressure = 0xd0
	// midiPitchBend is the pitch bend status.
	midiPitchBend = 0xe0
)

// WriteDMX writes value, clamped to [0, 1], into slots at the lane's address
// as an 8-bit level, or as a 16-bit coarse and fine pair on a fine lane.
// slots holds one universe's 512 data slots.
func WriteDMX(lane *s4wave_timeline.DmxLane, value float64, slots []byte) {
	// Write the 16-bit coarse and fine pair on a fine lane.
	idx := int(lane.GetAddress()) - 1
	v := clamp01(value)
	if lane.GetFine() {
		binary.BigEndian.PutUint16(slots[idx:], uint16(math.Round(v*65535)))
		return
	}

	// Write one 8-bit level.
	slots[idx] = byte(math.Round(v * 255))
}

// EncodeMIDI encodes value, clamped to [0, 1], as the lane's MIDI channel
// voice message. A note lane releases the note when the velocity rounds to
// zero.
func EncodeMIDI(lane *s4wave_timeline.MidiLane, value float64) []byte {
	// Scale the value to 7 bits and build the channel status base.
	ch := byte(lane.GetChannel()-1) & 0x0f //nolint:gosec // the mask keeps the 4-bit channel.
	num := byte(lane.GetNumber()) & 0x7f   //nolint:gosec // the mask keeps the 7-bit number.
	v7 := byte(math.Round(clamp01(value) * 127))

	// Build the message for the lane's kind.
	switch lane.GetKind() {
	case s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_NOTE:
		if v7 == 0 {
			return []byte{midiNoteOff | ch, num, 0}
		}
		return []byte{midiNoteOn | ch, num, v7}
	case s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_PITCH_BEND:
		bend := uint16(math.Round(clamp01(value) * 16383))
		return []byte{midiPitchBend | ch, byte(bend & 0x7f), byte(bend >> 7)} //nolint:gosec // bend is a 14-bit value split into two 7-bit bytes.
	case s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_PROGRAM_CHANGE:
		return []byte{midiProgramChange | ch, v7}
	case s4wave_timeline.MidiMessageKind_MIDI_MESSAGE_KIND_CHANNEL_PRESSURE:
		return []byte{midiChannelPressure | ch, v7}
	default:
		return []byte{midiControlChange | ch, num, v7}
	}
}

// EncodeOSC encodes value as an OSC 1.0 message to the lane's address with
// one float32 or int32 argument. A value outside the int32 range takes the
// nearest int32, and NaN takes zero.
func EncodeOSC(lane *s4wave_timeline.OscLane, value float64) []byte {
	// Encode the address and type tag as null-padded OSC strings.
	b := appendOSCString(nil, lane.GetAddress())
	if lane.GetArgType() == s4wave_timeline.OscArgType_OSC_ARG_TYPE_INT32 {
		b = appendOSCString(b, ",i")
		return binary.BigEndian.AppendUint32(b, uint32(oscInt32(value))) //nolint:gosec // OSC int32 is two's complement.
	}

	// Encode the default float32 argument.
	b = appendOSCString(b, ",f")
	return binary.BigEndian.AppendUint32(b, math.Float32bits(float32(value)))
}

// oscInt32 rounds value to the nearest int32, and NaN to zero.
func oscInt32(value float64) int32 {
	if math.IsNaN(value) {
		return 0
	}
	return int32(min(max(math.Round(value), math.MinInt32), math.MaxInt32))
}

// DecodeOSC decodes an OSC 1.0 message with one float32 or int32 argument
// and returns its address and value.
func DecodeOSC(b []byte) (string, float64, error) {
	// Read the address and type tag strings.
	addr, rest, err := readOSCString(b)
	if err != nil {
		return "", 0, errors.Wrap(err, "osc address")
	}
	tag, rest, err := readOSCString(rest)
	if err != nil {
		return "", 0, errors.Wrap(err, "osc type tag")
	}
	if len(rest) != 4 {
		return "", 0, errors.Errorf("osc argument is %d bytes, want 4", len(rest))
	}

	// Decode the single argument by its type tag.
	raw := binary.BigEndian.Uint32(rest)
	switch tag {
	case ",f":
		return addr, float64(math.Float32frombits(raw)), nil
	case ",i":
		return addr, float64(int32(raw)), nil //nolint:gosec // OSC int32 is two's complement.
	default:
		return "", 0, errors.Errorf("osc type tag %q unsupported", tag)
	}
}

// appendOSCString appends s with a null terminator padded to four bytes.
func appendOSCString(b []byte, s string) []byte {
	b = append(b, s...)
	return append(b, make([]byte, 4-len(s)%4)...)
}

// readOSCString reads one null-terminated, four-byte padded OSC string.
func readOSCString(b []byte) (string, []byte, error) {
	// Find the terminator and the padded end.
	end := 0
	for end < len(b) && b[end] != 0 {
		end++
	}
	padded := end + 4 - end%4
	if end == len(b) || padded > len(b) {
		return "", nil, errors.New("osc string is not terminated")
	}
	return string(b[:end]), b[padded:], nil
}

// clamp01 clamps v to [0, 1], mapping NaN to 0.
func clamp01(v float64) float64 {
	if !(v > 0) {
		return 0
	}
	return min(v, 1)
}
