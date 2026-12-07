//go:build !js && !tinygo

package transport_test

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/net/transport/inproc"
)

// TestLANUpgradeUpgradesInprocToPathLAN verifies that two SessionTransports
// linked over a base transport automatically exchange candidates over
// alpha/lan-upgrade/1 and upgrade subsequent streams to PathLAN UDP/QUIC.
func TestLANUpgradeUpgradesInprocToPathLAN(t *testing.T) {
	// Start two transports on one shared in-process network with LAN loopback upgrade.
	netw := inproc.NewNetwork()
	allowAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	ctx, _, peerA := newTestSessionTransport(t, "", allowAll, transport.WithInprocNetwork(netw), transport.WithLANUpgradeLoopback())
	_, _, peerB := newTestSessionTransport(t, "", allowAll, transport.WithInprocNetwork(netw), transport.WithLANUpgradeLoopback())
	for _, st := range []*transport.SessionTransport{peerA, peerB} {
		go func() { _ = st.Execute(ctx) }()
		if err := st.AwaitReady(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Register a test stream protocol on peerB to observe the chosen link path.
	const testProto = protocol.ID("test/lan-upgrade-probe/1")
	admitted := make(chan stream.Stream, 4)
	releaseHandler, err := peerB.ServeAuthorized(testProto, holdStreamHandler(admitted), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseHandler()

	// Establish the base in-process link between peerA and peerB.
	_, elRef, err := peerA.GetChildBus().AddDirective(
		ctx,
		link.NewEstablishLinkWithPeer(peerA.GetPeerID(), peerB.GetPeerID()),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer elRef.Release()

	// Wait until OpenStreamWithPeerEx selects the upgraded PathLAN UDP/QUIC link.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		ms, rel, err := link.OpenStreamWithPeerEx(
			ctx, peerA.GetChildBus(), testProto, peerA.GetPeerID(), peerB.GetPeerID(), 0, stream.OpenOpts{},
		)
		if err == nil {
			gotPath := link.GetPath(ms.GetLink())
			_ = ms.GetStream().Close()
			rel()
			if gotPath == link.PathLAN {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("stream did not upgrade to PathLAN before deadline")
}
