package signaling_rpc_frame

import (
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
)

// TestRemoteStreamsAreBounded checks that the remote cannot open stream zero,
// which no local stream uses, or an unlimited number of streams.
func TestRemoteStreamsAreBounded(t *testing.T) {
	// Count the streams the remote opens.
	conn, _, _ := dialEcho(t, t.Context())
	var accepted int
	accept := func(srpc.PacketWriter) (srpc.PacketDataHandler, srpc.CloseHandler) {
		accepted++
		return func([]byte) error { return nil }, func(error) {}
	}

	// Stream zero is not opened.
	conn.handleFrame(&Frame{StreamId: 0}, accept)
	if accepted != 0 {
		t.Fatal("stream zero was opened")
	}

	// Only the first 1024 streams are opened.
	const limit = 1024
	for id := range uint32(limit + 100) {
		conn.handleFrame(&Frame{StreamId: id + 1}, accept)
	}
	if accepted != limit {
		t.Fatalf("the remote opened %d streams, want %d", accepted, limit)
	}

	// Closing one makes room for another.
	conn.handleFrame(&Frame{StreamId: 1, Close: true}, accept)
	if err := conn.closeStream(1); err != nil {
		t.Fatal(err)
	}
	conn.handleFrame(&Frame{StreamId: limit + 200}, accept)
	if accepted != limit+1 {
		t.Fatal("a closed stream did not make room")
	}
}
