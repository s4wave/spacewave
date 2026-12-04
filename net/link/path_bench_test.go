package link

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
)

// benchLink is a MountedLink stub carrying a path class.
type benchLink struct {
	// path is the link's reported path class.
	path Path
}

// GetPath returns the stub's path class.
func (b benchLink) GetPath() Path {
	return b.path
}

// GetLinkUUID returns a stub link UUID.
func (b benchLink) GetLinkUUID() uint64 {
	return 1
}

// GetTransportUUID returns a stub transport UUID.
func (b benchLink) GetTransportUUID() uint64 {
	return 1
}

// GetRemoteTransportUUID returns a stub remote transport UUID.
func (b benchLink) GetRemoteTransportUUID() uint64 {
	return 1
}

// GetLocalPeer returns a stub local peer.
func (b benchLink) GetLocalPeer() peer.ID {
	return "a"
}

// GetRemotePeer returns a stub remote peer.
func (b benchLink) GetRemotePeer() peer.ID {
	return "b"
}

// OpenMountedStream reports an unopened stub stream.
func (b benchLink) OpenMountedStream(
	context.Context,
	protocol.ID,
	stream.OpenOpts,
) (MountedStream, error) {
	return nil, nil
}

// BenchmarkPickBestLink2Links measures the best-link selection over one
// peer holding two links, the typical WebRTC-plus-LAN pair.
func BenchmarkPickBestLink2Links(b *testing.B) {
	benchmarkPickBestLink(b, 2)
}

// BenchmarkPickBestLink3Links measures the best-link selection over one
// peer holding three links, the largest expected fan for one peer.
func BenchmarkPickBestLink3Links(b *testing.B) {
	benchmarkPickBestLink(b, 3)
}

// benchmarkPickBestLink measures the pure best-link selection over n links.
func benchmarkPickBestLink(b *testing.B, n int) {
	// Build the link set once outside the timed loop.
	links := make([]MountedLink, n)
	for i := range links {
		links[i] = benchLink{path: Path(i % 5)}
	}

	// Measure the selection helper with no per-call allocation.
	b.ReportAllocs()
	for b.Loop() {
		best := pickBestLink(links, nil)
		if best == nil {
			b.Fatal("no best link")
		}
	}
}
