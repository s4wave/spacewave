package transport_controller

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/sirupsen/logrus"
)

func TestLinkLossBroadcastsSnapshotWaiters(t *testing.T) {
	// Start a controller bus for observing transport link snapshots.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	b, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Prepare a transport controller with an active execution context.
	localPeer := peer.ID("local-peer")
	remotePeer := peer.ID("remote-peer")
	tpt := &testTransport{peerID: localPeer}
	c := NewController(
		le,
		b,
		controller.NewInfo("test", controller.MustParseVersion("0.0.0"), "test"),
		localPeer,
		false,
		nil,
	)
	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.execCtx = execCtx
		c.peerID = localPeer
		c.tpt = tpt
		broadcast()
	})

	// Subscribe to link establishment before registering the incoming link.
	h := c.buildTransportHandler(ctx)
	h.setTransport(tpt)
	_, waitEstablished := c.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{remotePeer})

	// Establish the peer link and verify the snapshot subscriber wakes.
	lnk := newTestLink(localPeer, remotePeer)
	h.HandleLinkEstablished(lnk)
	assertClosed(t, waitEstablished)

	// Verify the linked peer snapshot before closing and removing its link.
	linked, waitLost := c.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{remotePeer})
	if _, ok := linked[remotePeer]; !ok {
		t.Fatal("expected remote peer to be linked")
	}
	if err := lnk.Close(); err != nil {
		t.Fatal(err.Error())
	}
	h.HandleLinkLost(lnk)
	assertClosed(t, waitLost)

	// Verify the peer disappears from the snapshot after link loss.
	linked, _ = c.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{remotePeer})
	if _, ok := linked[remotePeer]; ok {
		t.Fatal("expected remote peer to be unlinked")
	}
}

// TestLinkLossKeepsSiblingPeerLinks checks that losing one of two links to a
// peer leaves the other open. Both links share one EstablishLinkWithPeer
// instance; ending its demand on the first loss closed the healthy sibling.
func TestLinkLossKeepsSiblingPeerLinks(t *testing.T) {
	// Start a transport controller with an active execution context.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	b, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}
	localPeer := peer.ID("local-peer")
	remotePeer := peer.ID("remote-peer")
	tpt := &testTransport{peerID: localPeer}
	c := NewController(
		le,
		b,
		controller.NewInfo("test", controller.MustParseVersion("0.0.0"), "test"),
		localPeer,
		false,
		nil,
	)
	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.execCtx = execCtx
		c.peerID = localPeer
		c.tpt = tpt
		broadcast()
	})
	h := c.buildTransportHandler(ctx)
	h.setTransport(tpt)

	// Mount two links to the same peer, as two LAN addresses would.
	first := newTestLink(localPeer, remotePeer)
	second := newTestLink(localPeer, remotePeer)
	second.uuid = 4
	h.HandleLinkEstablished(first)
	h.HandleLinkEstablished(second)

	// Lose the first link and give a wrongful close time to land.
	if err := first.Close(); err != nil {
		t.Fatal(err.Error())
	}
	h.HandleLinkLost(first)
	select {
	case <-second.closed:
		t.Fatal("losing one link closed the peer's other link")
	case <-time.After(500 * time.Millisecond):
	}

	// The peer stays linked through the second link.
	linked, _ := c.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{remotePeer})
	if _, ok := linked[remotePeer]; !ok {
		t.Fatal("expected remote peer to stay linked")
	}
}

// TestLinkLostBeforeMountUnregisters checks that a link whose loss is
// reported before its mount registers it leaves no stale entry. The loss
// found nothing to remove, so the registered closed link advertised the peer
// as linked forever and no dialer restarted.
func TestLinkLostBeforeMountUnregisters(t *testing.T) {
	// Start a transport controller with an active execution context.
	c, h := newTestController(t)
	localPeer, remotePeer := c.peerID, peer.ID("remote-peer")

	// Report the link lost before the transport reports it established.
	lnk := newTestLink(localPeer, remotePeer)
	if err := lnk.Close(); err != nil {
		t.Fatal(err.Error())
	}
	h.HandleLinkLost(lnk)
	h.HandleLinkEstablished(lnk)

	// The closed link must leave the peer unlinked.
	deadline := time.After(5 * time.Second)
	for {
		linked, waitCh := c.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{remotePeer})
		if _, ok := linked[remotePeer]; !ok {
			return
		}
		select {
		case <-waitCh:
		case <-deadline:
			t.Fatal("closed link stayed registered after its loss")
		}
	}
}

// TestReplacedLinkLossKeepsReplacement checks that the loss of a link that
// a same-UUID link replaced leaves the replacement registered and open.
func TestReplacedLinkLossKeepsReplacement(t *testing.T) {
	// Start a transport controller with an active execution context.
	c, h := newTestController(t)
	localPeer, remotePeer := c.peerID, peer.ID("remote-peer")

	// Mount a link, then replace it with another link of the same UUID.
	first := newTestLink(localPeer, remotePeer)
	second := newTestLink(localPeer, remotePeer)
	h.HandleLinkEstablished(first)
	h.HandleLinkEstablished(second)

	// Report the replaced link lost and give a wrongful removal time to land.
	h.HandleLinkLost(first)
	select {
	case <-second.closed:
		t.Fatal("losing the replaced link closed its replacement")
	case <-time.After(200 * time.Millisecond):
	}

	// The peer stays linked through the replacement.
	linked, _ := c.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{remotePeer})
	if _, ok := linked[remotePeer]; !ok {
		t.Fatal("expected remote peer to stay linked")
	}
}

// newTestController starts a transport controller with an active execution
// context and its transport handler.
func newTestController(t *testing.T) (*Controller, *transportHandler) {
	// Start a controller bus for the transport controller.
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	b, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Bind the controller to a test transport and execution context.
	localPeer := peer.ID("local-peer")
	tpt := &testTransport{peerID: localPeer}
	c := NewController(
		le,
		b,
		controller.NewInfo("test", controller.MustParseVersion("0.0.0"), "test"),
		localPeer,
		false,
		nil,
	)
	execCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Publish the execution state to link registration.
		c.execCtx = execCtx
		c.peerID = localPeer
		c.tpt = tpt
		broadcast()
	})

	// Supply the transport to the link callbacks.
	h := c.buildTransportHandler(ctx)
	h.setTransport(tpt)
	return c, h
}

func assertClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal("expected wait channel to close")
	}
}

type testTransport struct {
	peerID peer.ID
}

func (t *testTransport) Execute(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func (t *testTransport) GetUUID() uint64 {
	return 1
}

func (t *testTransport) GetPeerID() peer.ID {
	return t.peerID
}

func (t *testTransport) Close() error {
	return nil
}

type testLink struct {
	uuid       uint64
	localPeer  peer.ID
	remotePeer peer.ID
	closed     chan struct{}
}

func newTestLink(localPeer, remotePeer peer.ID) *testLink {
	return &testLink{
		uuid:       2,
		localPeer:  localPeer,
		remotePeer: remotePeer,
		closed:     make(chan struct{}),
	}
}

func (l *testLink) GetUUID() uint64 {
	return l.uuid
}

func (l *testLink) GetTransportUUID() uint64 {
	return 1
}

func (l *testLink) OpenStream(opts stream.OpenOpts) (stream.Stream, error) {
	return nil, io.EOF
}

func (l *testLink) AcceptStream() (stream.Stream, stream.OpenOpts, error) {
	<-l.closed
	return nil, stream.OpenOpts{}, io.EOF
}

func (l *testLink) GetRemotePeer() peer.ID {
	return l.remotePeer
}

func (l *testLink) GetLocalPeer() peer.ID {
	return l.localPeer
}

func (l *testLink) GetRemoteTransportUUID() uint64 {
	return 3
}

func (l *testLink) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}

var (
	_ transport.Transport = (*testTransport)(nil)
	_ link.Link           = (*testLink)(nil)
)
