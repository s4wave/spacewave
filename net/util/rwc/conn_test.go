package rwc

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

// TestConn tests the conn.
func TestConn(t *testing.T) {
	// Prepare the connection test context.
	ctx := context.Background()

	// Create the first peer for the local connection address.
	peer1, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Create the second peer for the remote connection address.
	peer2, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Connect the peer addresses with an in-memory stream pair.
	a1, a2 := peer.NewNetAddr(peer1.GetPeerID()), peer.NewNetAddr(peer2.GetPeerID())
	c1, c2 := net.Pipe()

	// Wrap both stream ends with buffered connections.
	pc1 := NewConn(ctx, c1, a1, a2, 10)
	pc2 := NewConn(ctx, c2, a2, a1, 10)

	// Send the test payload and require a complete write.
	data := []byte("testing 1234")
	n, err := pc1.Write(data)
	if err == nil && n != len(data) {
		err = errors.Errorf("expected to write %d but wrote %d", len(data), n)
	}
	if err != nil {
		t.Fatal(err.Error())
	}

	// Receive the payload through the remote connection.
	outData := make([]byte, len(data)*2)
	on, err := pc2.Read(outData)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify that the received payload has the expected length.
	outData = outData[:on]
	if on != len(data) {
		t.Fatalf(
			"length incorrect received %v != %v data: %v",
			on,
			len(data),
			string(outData),
		)
	}
}

// TestConnReadKeepsRemainder checks that a Read into a small buffer leaves the
// rest of the received bytes for the next one.
func TestConnReadKeepsRemainder(t *testing.T) {
	// Receive a payload larger than the read buffer.
	c1, c2 := net.Pipe()
	conn := NewConn(t.Context(), c2, nil, nil, 0)
	defer conn.Close()
	data := []byte("a payload longer than the buffer")
	go func() {
		_, _ = c1.Write(data)
		_ = c1.Close()
	}()

	// Read it five bytes at a time.
	var got []byte
	buf := make([]byte, 5)
	for {
		n, err := conn.Read(buf)
		got = append(got, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("read %q, want %q", got, data)
	}
}
