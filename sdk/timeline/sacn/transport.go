package s4wave_timeline_sacn

import "context"

// Transport sends one encoded E1.31 packet for a universe. Implementations
// copy pkt before returning if they retain it.
type Transport interface {
	// SendPacket sends the encoded packet for universe.
	SendPacket(ctx context.Context, universe uint16, pkt []byte) error
}
