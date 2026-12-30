//go:build !tinygo

package link_test

import (
	"context"
	"sync"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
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
	// ctrl controls the in-process transport.
	ctrl *transport_controller.Controller
	// stop stops the in-process transport.
	stop func()
	// inproc is the peer's in-process transport.
	inproc *inproc.Inproc
	// udpAddr is the peer's UDP listen address, set by startUdp.
	udpAddr string
}

// newLinkTestPeer starts a testbed with an inproc transport and waits for its
// controller to run. startUdp adds the UDP transport.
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
	return &linkTestPeer{tb: tb, ctrl: inprocTpc, stop: inprocRef.Release, inproc: ipe}
}

// startUdp starts the peer's UDP transport on an ephemeral loopback port with
// the given dialers. The transport reads its config while it runs, so the
// dialers are fixed here and never changed afterward.
func (p *linkTestPeer) startUdp(t *testing.T, ctx context.Context, dialers map[string]*dialer.DialerOpts) {
	t.Helper()

	// Start the UDP transport controller.
	udpConf := &udp.Config{
		TransportPeerId: p.tb.PeerID.String(),
		ListenAddr:      "127.0.0.1:0",
		Dialers:         dialers,
	}
	udpTpc, _, udpRef, err := loader.WaitExecControllerRunningTyped[*transport_controller.Controller](
		ctx,
		p.tb.Bus,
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
	p.udpAddr = udpt.LocalAddr().String()
}

// wireInproc connects the inproc endpoints of two peers.
func wireInproc(ctx context.Context, a, b *linkTestPeer) {
	a.inproc.ConnectToInproc(ctx, b.inproc)
	b.inproc.ConnectToInproc(ctx, a.inproc)
}

// linkPathWatch records which path classes an EstablishLinkWithPeer directive
// has offered as values. A transport controller registers a link before its
// resolver offers it, so the directive's values, not the controller, show
// which links a stream open can choose.
type linkPathWatch struct {
	mtx  sync.Mutex
	seen map[link.Path]chan struct{}
}

// newLinkPathWatch watches for values of the given path classes.
func newLinkPathWatch(paths ...link.Path) *linkPathWatch {
	w := &linkPathWatch{seen: make(map[link.Path]chan struct{}, len(paths))}
	for _, path := range paths {
		w.seen[path] = make(chan struct{})
	}
	return w
}

// handler returns the directive handler that marks each offered path.
func (w *linkPathWatch) handler() directive.ReferenceHandler {
	return directive.NewCallbackHandler(
		func(v directive.AttachedValue) {
			ml, ok := v.GetValue().(link.MountedLink)
			if !ok {
				return
			}
			path := link.GetPath(ml)
			w.mtx.Lock()
			defer w.mtx.Unlock()
			if ch, ok := w.seen[path]; ok {
				close(ch)
				delete(w.seen, path)
			}
		},
		nil,
		nil,
	)
}

// wait waits until the directive offered a link of the path class.
func (w *linkPathWatch) wait(t *testing.T, ctx context.Context, path link.Path) {
	t.Helper()
	w.mtx.Lock()
	ch, ok := w.seen[path]
	w.mtx.Unlock()
	if !ok {
		return
	}
	select {
	case <-ctx.Done():
		t.Fatalf("no link with path %v was offered", path)
	case <-ch:
	}
}

// TestOpenStreamWithPeerExPrefersHigherRankedLink checks that a peer holding
// both an inproc link (PathUnknown) and a loopback UDP link (PathLAN) opens
// its stream on the higher-ranked UDP link.
func TestOpenStreamWithPeerExPrefersHigherRankedLink(t *testing.T) {
	// Start two peers. The remote peer listens on UDP from the start.
	ctx := t.Context()
	local := newLinkTestPeer(t, ctx)
	remote := newLinkTestPeer(t, ctx)
	remote.startUdp(t, ctx, nil)
	localPeerID := local.tb.PeerID
	remotePeerID := remote.tb.PeerID

	// Hold the link demand that drives the transports to dial the peer, and
	// watch the links it offers.
	paths := newLinkPathWatch(link.PathUnknown, link.PathLAN)
	_, elRef, err := local.tb.Bus.AddDirective(
		ctx,
		link.NewEstablishLinkWithPeer(localPeerID, remotePeerID),
		paths.handler(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer elRef.Release()

	// Link the inproc transport first so the first offered link ranks below
	// the UDP link that arrives after it.
	wireInproc(ctx, local, remote)
	paths.wait(t, ctx, link.PathUnknown)

	// Start the local UDP transport with a dialer for the remote peer, and
	// wait until the directive offers the higher-ranked UDP link.
	local.startUdp(t, ctx, map[string]*dialer.DialerOpts{
		remotePeerID.String(): {Address: remote.udpAddr},
	})
	paths.wait(t, ctx, link.PathLAN)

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

// stubLink is a MountedLink with a fixed path class whose stream opens fail
// with openErr, or succeed when openErr is nil.
type stubLink struct {
	// uuid is the link UUID.
	uuid uint64
	// path is the link's reported path class.
	path link.Path
	// openErr is the error OpenMountedStream returns.
	openErr error
}

// GetPath returns the stub's path class.
func (l *stubLink) GetPath() link.Path { return l.path }

// GetLinkUUID returns the stub's link UUID.
func (l *stubLink) GetLinkUUID() uint64 { return l.uuid }

// GetTransportUUID returns a stub transport UUID.
func (l *stubLink) GetTransportUUID() uint64 { return 1 }

// GetRemoteTransportUUID returns a stub remote transport UUID.
func (l *stubLink) GetRemoteTransportUUID() uint64 { return 2 }

// GetLocalPeer returns the stub local peer.
func (l *stubLink) GetLocalPeer() peer.ID { return "local" }

// GetRemotePeer returns the stub remote peer.
func (l *stubLink) GetRemotePeer() peer.ID { return "remote" }

// OpenMountedStream returns openErr, or a stream on this link when it is nil.
func (l *stubLink) OpenMountedStream(
	_ context.Context,
	protocolID protocol.ID,
	opts stream.OpenOpts,
) (link.MountedStream, error) {
	if l.openErr != nil {
		return nil, l.openErr
	}
	return &stubStream{lnk: l, protocolID: protocolID, opts: opts}, nil
}

// stubStream is a MountedStream on a stubLink with no underlying stream.
type stubStream struct {
	// lnk is the link carrying the stream.
	lnk *stubLink
	// protocolID is the stream's protocol.
	protocolID protocol.ID
	// opts are the options the stream opened with.
	opts stream.OpenOpts
}

// GetStream returns nil: the stub carries no data.
func (s *stubStream) GetStream() stream.Stream { return nil }

// GetProtocolID returns the stream's protocol.
func (s *stubStream) GetProtocolID() protocol.ID { return s.protocolID }

// GetOpenOpts returns the options the stream opened with.
func (s *stubStream) GetOpenOpts() stream.OpenOpts { return s.opts }

// GetPeerID returns the remote peer.
func (s *stubStream) GetPeerID() peer.ID { return s.lnk.GetRemotePeer() }

// GetLink returns the link carrying the stream.
func (s *stubStream) GetLink() link.MountedLink { return s.lnk }

// TestOpenStreamWithPeerExSkipsClosedLink checks that a stream open skips a
// link that closed before the directive withdrew it, and opens on the next
// live link instead of failing. The directive offers its values after the
// transport controller removes a link, so a caller can see a closed link.
func TestOpenStreamWithPeerExSkipsClosedLink(t *testing.T) {
	// Start a bus with no peer, so only the stub handler resolves links.
	ctx := t.Context()
	tb, err := testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()), testbed.TestbedOpts{NoPeer: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Offer a closed LAN link that outranks a live inproc-class link.
	closed := &stubLink{uuid: 1, path: link.PathLAN, openErr: link.ErrLinkClosed}
	live := &stubLink{uuid: 2, path: link.PathUnknown}
	rel, err := tb.Bus.AddHandler(directive.NewFuncHandler(
		func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
			if _, ok := di.GetDirective().(link.EstablishLinkWithPeer); !ok {
				return nil, nil
			}
			vals := []link.MountedLink{closed, live}
			return directive.R(directive.NewValueResolver(vals), nil)
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// The open skips the closed link and lands on the live one.
	ms, release, err := link.OpenStreamWithPeerEx(
		ctx,
		tb.Bus,
		stream_echo.DefaultProtocolID,
		"local",
		"remote",
		0,
		stream.OpenOpts{},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if got := ms.GetLink(); got != link.MountedLink(live) {
		t.Fatalf("stream link = %v, want the live link", got)
	}
}
