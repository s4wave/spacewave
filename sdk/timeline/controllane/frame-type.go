package s4wave_timeline_controllane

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
