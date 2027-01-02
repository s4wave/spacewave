package psecho

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"testing"
	"time"

	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// idleStream is a stream whose remote end sends nothing.
type idleStream struct {
	retryStream
	// lnk is the stream's link.
	lnk link.MountedLink
	// remote is the remote peer.
	remote peer.ID
}

// GetLink returns the link.
func (s *idleStream) GetLink() link.MountedLink { return s.lnk }

// GetPeerID returns the remote peer.
func (s *idleStream) GetPeerID() peer.ID { return s.remote }

// idleLink is the link of an idleStream.
type idleLink struct {
	link.MountedLink
	// local is the local peer.
	local peer.ID
}

// GetLocalPeer returns the local peer.
func (l *idleLink) GetLocalPeer() peer.ID { return l.local }

// TestIncomingStreamEndsWithContext checks that a stream whose peer is silent
// ends with its context instead of holding the link open.
func TestIncomingStreamEndsWithContext(t *testing.T) {
	// Register an incoming stream on a controller with a bus.
	c := newTestController(t)
	b, _, err := controllerbus_core.NewCoreBus(t.Context(), logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	c.b = b
	local, remote := net.Pipe()
	defer remote.Close()
	pid := newTestPeerID(t)
	key := sessionKey{PeerID: pid, Nonce: 1}
	c.incoming[key] = &idleStream{
		retryStream: retryStream{strm: local},
		lnk:         &idleLink{local: newTestPeerID(t)},
		remote:      pid,
	}

	// Run the stream until it waits for the peer, then cancel it.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.runIncomingStream(ctx, key) }()
	if _, err := remote.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived its context")
	}
}

// TestUnclaimedStreamClosesWithController checks that a stream which arrives as
// the controller stops is closed, although no routine handles it.
func TestUnclaimedStreamClosesWithController(t *testing.T) {
	// Queue a stream on a controller that stops before its routine runs.
	c := newTestController(t)
	local, remote := net.Pipe()
	defer remote.Close()
	if err := c.HandleMountedStream(t.Context(), &idleStream{retryStream: retryStream{strm: local}, remote: newTestPeerID(t)}); err != nil {
		t.Fatal(err)
	}
	c.closeQueuedStreams()

	// The peer's end of the stream reports the close.
	read := make(chan error, 1)
	go func() {
		_, err := remote.Read(make([]byte, 1))
		read <- err
	}()
	select {
	case err := <-read:
		if err != io.EOF {
			t.Fatalf("read = %v, want io.EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived its controller")
	}
}

// newTestPeerID returns the id of a new key.
func newTestPeerID(t *testing.T) peer.ID {
	t.Helper()
	_, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// TestWantListDropsMalformedRefs checks that a ref that names no block does not
// enter a peer's want list, where it would fail the batch check of the rest.
func TestWantListDropsMalformedRefs(t *testing.T) {
	// Announce one real want beside one whose hash is too short.
	c := newTestController(t)
	b, _, err := controllerbus_core.NewCoreBus(t.Context(), logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	c.b = b
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bad := &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_SHA256, Hash: []byte("short")}}
	data, err := (&PubSubMessage{
		TimestampUnixNano: 1,
		WantRefs:          []*block.BlockRef{bad, mustTestBlockRef(t, "wanted")},
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}

	// Receive it under a canceled context, which skips the bucket lookup.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.handleIncomingMessage(ctx, &testMessage{from: "remote", data: data}, key)
	if n := len(c.remotePeers["remote"].wantRefs); n != 1 {
		t.Fatalf("%d wanted refs, want 1", n)
	}
}
