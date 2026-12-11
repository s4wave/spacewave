package s4wave_timeline_sacn

import "context"

// LoopbackPacket is one packet delivered by a LoopbackTransport.
type LoopbackPacket struct {
	// Universe is the universe the packet was sent for.
	Universe uint16
	// Data is a private copy of the encoded packet.
	Data []byte
}

// LoopbackTransport delivers E1.31 packets to an in-process channel, for
// tests and for local visualizers.
type LoopbackTransport struct {
	// packets carries sent packets to the reader.
	packets chan LoopbackPacket
}

// NewLoopbackTransport builds a loopback transport buffering up to size
// packets before SendPacket blocks.
func NewLoopbackTransport(size int) *LoopbackTransport {
	return &LoopbackTransport{packets: make(chan LoopbackPacket, size)}
}

// SendPacket copies pkt onto the channel, waiting for room or ctx.
func (t *LoopbackTransport) SendPacket(ctx context.Context, universe uint16, pkt []byte) error {
	// Copy the packet so the sender can reuse its buffer.
	msg := LoopbackPacket{Universe: universe, Data: append([]byte(nil), pkt...)}
	select {
	case t.packets <- msg:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Packets returns the channel carrying sent packets.
func (t *LoopbackTransport) Packets() <-chan LoopbackPacket {
	return t.packets
}

// _ is a type assertion.
var _ Transport = (*LoopbackTransport)(nil)
