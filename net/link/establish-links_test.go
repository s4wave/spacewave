//go:build !tinygo

package link_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/stream"
	stream_echo "github.com/s4wave/spacewave/net/stream/echo"
	"github.com/s4wave/spacewave/net/testbed"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/s4wave/spacewave/net/transport/inproc"
	"github.com/s4wave/spacewave/net/transport/udp"
	"github.com/sirupsen/logrus"
)

// linkTestPeer is one testbed peer holding an inproc and a UDP transport.
type linkTestPeer struct {
	// tb is the peer's bus testbed.
	tb *testbed.Testbed
	// inproc is the peer's in-process transport.
	inproc *inproc.Inproc
	// udpConf is the live UDP transport configuration.
	udpConf *udp.Config
	// udpTpc is the peer's UDP transport controller.
	udpTpc *transport_controller.Controller
	// inprocTpc is the peer's inproc transport controller.
	inprocTpc *transport_controller.Controller
	// udpAddr is the peer's UDP listen address.
	udpAddr string
}

// newLinkTestPeer starts a testbed with an inproc and a UDP transport and
// waits for both controllers to run.
func newLinkTestPeer(t *testing.T, ctx context.Context) *linkTestPeer {
	t.Helper()

	// Start the bus testbed with a generated peer.
	tb, err := testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()), testbed.TestbedOpts{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Register the inproc and UDP transport factories with the bus.
	tb.StaticResolver.AddFactory(inproc.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(udp.NewFactory(tb.Bus))
	inprocConf := &inproc.Config{TransportPeerId: tb.PeerID.String()}
	inprocTpc, _, inprocRef, err := loader.WaitExecControllerRunningTyped[*transport_controller.Controller](
		ctx,
		tb.Bus,
		resolver.NewLoadControllerWithConfig(inprocConf),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inprocRef.Release)
	itp, err := inprocTpc.GetTransport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ipe, ok := itp.(*inproc.Inproc)
	if !ok {
		t.Fatalf("unexpected inproc transport type %T", itp)
	}

	// Start the UDP transport controller on an ephemeral loopback port.
	udpConf := &udp.Config{
		TransportPeerId: tb.PeerID.String(),
		ListenAddr:      "127.0.0.1:0",
		Dialers:         make(map[string]*dialer.DialerOpts),
	}
	udpTpc, _, udpRef, err := loader.WaitExecControllerRunningTyped[*transport_controller.Controller](
		ctx,
		tb.Bus,
		resolver.NewLoadControllerWithConfig(udpConf),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(udpRef.Release)
	utp, err := udpTpc.GetTransport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	udpt, ok := utp.(*udp.UDP)
	if !ok {
		t.Fatalf("unexpected udp transport type %T", utp)
	}

	return &linkTestPeer{
		tb:        tb,
		inproc:    ipe,
		udpConf:   udpConf,
		udpTpc:    udpTpc,
		inprocTpc: inprocTpc,
		udpAddr:   udpt.LocalAddr().String(),
	}
}

// wireInproc connects the inproc endpoints of two peers.
func wireInproc(ctx context.Context, a, b *linkTestPeer) {
	a.inproc.ConnectToInproc(ctx, b.inproc)
	b.inproc.ConnectToInproc(ctx, a.inproc)
}

// wireUdp points each UDP transport's dialer at the other peer's address.
func wireUdp(a, b *linkTestPeer) {
	a.udpConf.Dialers[b.tb.PeerID.String()] = &dialer.DialerOpts{Address: b.udpAddr}
	b.udpConf.Dialers[a.tb.PeerID.String()] = &dialer.DialerOpts{Address: a.udpAddr}
}

// waitTransportLink waits until tpc holds a link to the remote peer.
func waitTransportLink(
	t *testing.T,
	ctx context.Context,
	tpc *transport_controller.Controller,
	remote peer.ID,
) {
	t.Helper()

	// Wait for the transport controller to mount the remote peer's link.
	for {
		linked, waitCh := tpc.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{remote})
		if _, ok := linked[remote]; ok {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("transport never mounted the remote peer")
		case <-waitCh:
		case <-time.After(time.Second):
			// Re-snapshot on a timeout in case a change was missed.
		}
	}
}

// TestOpenStreamWithPeerExPrefersHigherRankedLink checks that a peer holding
// both an inproc link (PathUnknown) and a loopback UDP link (PathLAN) opens
// its stream on the higher-ranked UDP link.
func TestOpenStreamWithPeerExPrefersHigherRankedLink(t *testing.T) {
	// Start two peers, each holding an inproc and a loopback UDP transport.
	ctx := t.Context()
	local := newLinkTestPeer(t, ctx)
	remote := newLinkTestPeer(t, ctx)
	localPeerID := local.tb.PeerID
	remotePeerID := remote.tb.PeerID

	// Hold the link demand that drives both transports to dial the peer.
	_, elRef, err := local.tb.Bus.AddDirective(
		ctx,
		link.NewEstablishLinkWithPeer(localPeerID, remotePeerID),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer elRef.Release()

	// Link the inproc transport first so the first attached link ranks
	// below the UDP link that arrives after it.
	wireInproc(ctx, local, remote)
	waitTransportLink(t, ctx, local.inprocTpc, remotePeerID)

	// Wire the UDP dialers so the UDP transport dials the remote peer, and
	// wait until the higher-ranked UDP link mounts beside the inproc link.
	wireUdp(local, remote)
	waitTransportLink(t, ctx, local.udpTpc, remotePeerID)

	// Open a stream to the remote peer over the echo protocol.
	ms, release, err := link.OpenStreamWithPeerEx(
		ctx,
		local.tb.Bus,
		stream_echo.DefaultProtocolID,
		localPeerID,
		remotePeerID,
		0,
		stream.OpenOpts{},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer ms.GetStream().Close()

	// The chosen link reports the loopback LAN path class.
	if got := link.GetPath(ms.GetLink()); got != link.PathLAN {
		t.Fatalf("stream path = %v, want %v", got, link.PathLAN)
	}
}
