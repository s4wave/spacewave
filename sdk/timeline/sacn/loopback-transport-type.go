package s4wave_timeline_sacn

// LoopbackTransport delivers E1.31 packets to an in-process channel, for
// tests and for local visualizers.
type LoopbackTransport struct {
	// packets carries sent packets to the reader.
	packets chan LoopbackPacket
}
