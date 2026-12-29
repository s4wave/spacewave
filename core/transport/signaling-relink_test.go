//go:build !js && !tinygo

package transport

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ws "github.com/aperturerobotics/go-websocket"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	signaling_rpc "github.com/s4wave/spacewave/net/signaling/rpc"
	signaling_rpc_frame "github.com/s4wave/spacewave/net/signaling/rpc/frame"
	signaling_rpc_server "github.com/s4wave/spacewave/net/signaling/rpc/server"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// relinkProbeHandler writes "ok" on each accepted probe stream and closes it.
type relinkProbeHandler struct{}

// HandleMountedStream answers a probe stream with "ok".
func (relinkProbeHandler) HandleMountedStream(_ context.Context, ms link.MountedStream) error {
	strm := ms.GetStream()
	_, _ = strm.Write([]byte("ok"))
	return strm.Close()
}

// _ is a type assertion.
var _ link.MountedStreamHandler = relinkProbeHandler{}

// relinkSignalingPeerKey keys the WebSocket caller identity on the test server.
type relinkSignalingPeerKey struct{}

// silentWSProxy forwards TCP connections to targetAddr and can silently blackhole
// the first WebSocket connection without delivering TCP FIN or RST.
type silentWSProxy struct {
	// listener accepts client connections on loopback.
	listener net.Listener
	// targetAddr is the upstream signaling server host:port.
	targetAddr string
	// done closes when the proxy shuts down.
	done chan struct{}
	// closeOnce ensures Close runs once.
	closeOnce sync.Once
	// wg waits for active connection handlers during cleanup.
	wg sync.WaitGroup
	// wsCount counts forwarded WebSocket upgrade connections.
	wsCount atomic.Int32
	// firstSilenced switches the first WebSocket connection into blackhole mode.
	firstSilenced atomic.Bool
	// mtx guards conns for deterministic cleanup.
	mtx sync.Mutex
	// conns tracks open client and upstream connections so Close unblocks reads.
	conns map[net.Conn]struct{}
}

// newSilentWSProxy starts a loopback TCP proxy in front of targetAddr.
func newSilentWSProxy(t *testing.T, targetAddr string) *silentWSProxy {
	// Bind an ephemeral loopback listener.
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &silentWSProxy{
		listener:   ln,
		targetAddr: targetAddr,
		done:       make(chan struct{}),
		conns:      make(map[net.Conn]struct{}),
	}
	t.Cleanup(p.Close)

	// Accept and forward connections until cleanup.
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			clientConn, err := ln.Accept()
			if err != nil {
				return
			}
			p.wg.Add(1)
			go func() {
				defer p.wg.Done()
				p.handleConn(clientConn)
			}()
		}
	}()
	return p
}

// URL returns the HTTP base URL for the proxy.
func (p *silentWSProxy) URL() string {
	return "http://" + p.listener.Addr().String()
}

// silenceFirstWS drops all subsequent traffic on the first WebSocket socket
// without closing its TCP connection.
func (p *silentWSProxy) silenceFirstWS() {
	p.firstSilenced.Store(true)
}

// Close stops accepting connections, closes open sockets, and waits for handlers.
func (p *silentWSProxy) Close() {
	p.closeOnce.Do(func() {
		close(p.done)
		_ = p.listener.Close()
		p.mtx.Lock()
		for c := range p.conns {
			_ = c.Close()
		}
		p.mtx.Unlock()
		p.wg.Wait()
	})
}

// trackConn records c for shutdown cleanup and returns a cleanup callback.
func (p *silentWSProxy) trackConn(c net.Conn) func() {
	// Register the connection unless shutdown already began.
	p.mtx.Lock()
	select {
	case <-p.done:
		p.mtx.Unlock()
		_ = c.Close()
		return func() {}
	default:
		p.conns[c] = struct{}{}
		p.mtx.Unlock()
	}

	// Remove and close the connection when its handler finishes.
	return func() {
		p.mtx.Lock()
		delete(p.conns, c)
		p.mtx.Unlock()
		_ = c.Close()
	}
}

// handleConn forwards one TCP connection to targetAddr, tagging the first
// signaling WebSocket upgrade so silenceFirstWS can blackhole it.
func (p *silentWSProxy) handleConn(clientConn net.Conn) {
	// Track client and upstream sockets for clean teardown.
	defer p.trackConn(clientConn)()
	upstreamConn, err := net.Dial("tcp", p.targetAddr)
	if err != nil {
		return
	}
	defer p.trackConn(upstreamConn)()

	// Inspect the first HTTP chunk to identify the first WebSocket upgrade.
	buf := make([]byte, 4096)
	n, err := clientConn.Read(buf)
	if n > 0 {
		if _, werr := upstreamConn.Write(buf[:n]); werr != nil {
			return
		}
	}
	if err != nil {
		return
	}
	isFirstWS := bytes.Contains(buf[:n], []byte("/api/signal/ws")) && p.wsCount.Add(1) == 1

	// Copy bidirectionally, parking in place when the first WebSocket is silenced.
	var copyWG sync.WaitGroup
	copyDir := func(dst, src net.Conn) {
		defer copyWG.Done()
		b := make([]byte, 4096)
		for {
			nr, rerr := src.Read(b)
			if isFirstWS && p.firstSilenced.Load() {
				<-p.done
				return
			}
			if nr > 0 {
				if _, werr := dst.Write(b[:nr]); werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}
	copyWG.Add(2)
	go copyDir(upstreamConn, clientConn)
	go copyDir(clientConn, upstreamConn)
	copyWG.Wait()
}

// newTestRelayServer starts a signaling HTTP/WS server matching the cloud endpoints.
func newTestRelayServer(t *testing.T) *httptest.Server {
	// Register the signaling RPC server identified by ticket peer ID.
	t.Helper()
	relay := signaling_rpc_server.NewServerWithIdentify(
		logrus.New().WithField("test", t.Name()),
		func(ctx context.Context) (peer.ID, error) {
			pid, ok := ctx.Value(relinkSignalingPeerKey{}).(peer.ID)
			if !ok {
				return "", errors.New("signaling caller has no ticket")
			}
			return pid, nil
		},
	)
	mux := srpc.NewMux()
	if err := signaling_rpc.SRPCRegisterSignaling(mux, relay); err != nil {
		t.Fatal(err)
	}

	// Issue peer tickets with Connection: close so WebSocket upgrades open fresh sockets.
	routes := http.NewServeMux()
	routes.HandleFunc("POST /api/signal/ticket", func(w http.ResponseWriter, r *http.Request) {
		data, err := (&api.SignalTicketResponse{Token: r.Header.Get("X-Peer-ID")}).MarshalVT()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Connection", "close")
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	})

	// Serve signaling RPC frames over the upgraded WebSocket.
	routes.HandleFunc("GET /api/signal/ws", func(w http.ResponseWriter, r *http.Request) {
		pid, err := peer.IDB58Decode(r.URL.Query().Get("tk"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		conn, err := ws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := context.WithValue(r.Context(), relinkSignalingPeerKey{}, pid)
		_ = signaling_rpc_frame.NewConn(ctx, conn).ReadPump(signaling_rpc_frame.NewServerAccept(ctx, mux))
	})
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	return server
}

// startSignalingPeer constructs and starts a SessionTransport with privKey.
func startSignalingPeer(
	t *testing.T,
	ctx context.Context,
	privKey crypto.PrivKey,
	signalingURL string,
	pingInterval, pingTimeout, retryDelay time.Duration,
) (*SessionTransport, func()) {
	// Create a dedicated testbed bus for this peer lifetime.
	t.Helper()
	peerCtx, cancel := context.WithCancel(ctx)
	tb, err := testbed.Default(peerCtx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	allowAll := WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	st, err := NewSessionTransport(
		logrus.New().WithField("test", t.Name()),
		tb.Bus,
		privKey,
		signalingURL,
		"",
		allowAll,
	)
	if err != nil {
		tb.Release()
		cancel()
		t.Fatal(err)
	}
	st.signalingPingInterval = pingInterval
	st.signalingPingTimeout = pingTimeout
	st.signalingRetryDelay = retryDelay

	// Run the session transport and await local readiness.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = st.Execute(peerCtx)
	}()
	if err := st.AwaitReady(peerCtx); err != nil {
		cancel()
		<-done
		tb.Release()
		t.Fatal(err)
	}
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			<-done
			tb.Release()
		})
	}
	t.Cleanup(stop)
	return st, stop
}

// probePeerStream opens protocolID from src to dst and waits for the "ok" reply.
func probePeerStream(
	ctx context.Context,
	src, dst *SessionTransport,
	protocolID protocol.ID,
) error {
	// Open a stream over the best available link and read the probe payload.
	ms, rel, err := link.OpenStreamWithPeerEx(
		ctx,
		src.GetChildBus(),
		protocolID,
		src.GetPeerID(),
		dst.GetPeerID(),
		0,
		stream.OpenOpts{},
	)
	if err != nil {
		return err
	}
	defer rel()
	strm := ms.GetStream()
	stopClose := context.AfterFunc(ctx, func() { _ = strm.Close() })
	defer stopClose()
	defer func() { _ = strm.Close() }()

	buf := make([]byte, 2)
	if _, err := io.ReadFull(strm, buf); err != nil {
		return err
	}
	if string(buf) != "ok" {
		return errors.Errorf("unexpected probe reply %q", string(buf))
	}
	return nil
}

// TestPairedDeviceRelinksAfterOwnerRestartWithSilentSignalingSocket verifies
// that a paired Device whose signaling WebSocket went half-open still detects
// the silent socket via ping timeout, reconnects signaling, and relinks quickly
// after the owner restarts.
func TestPairedDeviceRelinksAfterOwnerRestartWithSilentSignalingSocket(t *testing.T) {
	// Start the signaling relay and place a blackhole-capable proxy in front of
	// the Device only, leaving the Owner on the direct relay URL.
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(cancel)
	relay := newTestRelayServer(t)
	deviceProxy := newSilentWSProxy(t, relay.Listener.Addr().String())

	// Generate distinct identities for the Owner and the paired Device.
	ownerPriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	devicePriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Start the Device (with fast ping timeouts) and the initial Owner daemon.
	device, _ := startSignalingPeer(t, ctx, devicePriv, deviceProxy.URL(), 25*time.Millisecond, 75*time.Millisecond, 10*time.Millisecond)
	owner1, stopOwner1 := startSignalingPeer(t, ctx, ownerPriv, relay.URL, 0, 0, 0)

	// Serve a probe protocol on the Device to verify end-to-end reachability.
	const probeProto = protocol.ID("test/paired-device-relink/1")
	releaseProbe, err := device.ServeAuthorized(probeProto, relinkProbeHandler{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseProbe()

	// Retain mutual peer links, matching paired Device and Owner P2P sync.
	_, devLinkRef, err := device.GetChildBus().AddDirective(
		ctx,
		link.NewEstablishLinkWithPeer(device.GetPeerID(), owner1.GetPeerID()),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer devLinkRef.Release()
	_, owner1LinkRef, err := owner1.GetChildBus().AddDirective(
		ctx,
		link.NewEstablishLinkWithPeer(owner1.GetPeerID(), device.GetPeerID()),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Confirm the initial paired link carries traffic from Owner to Device.
	initCtx, initCancel := context.WithTimeout(ctx, 10*time.Second)
	err = probePeerStream(initCtx, owner1, device, probeProto)
	initCancel()
	if err != nil {
		t.Fatalf("initial owner-to-device probe failed: %v", err)
	}

	// Silently blackhole the Device signaling socket while the direct link is up,
	// then restart the Owner daemon with the same identity.
	deviceProxy.silenceFirstWS()
	owner1LinkRef.Release()
	stopOwner1()
	owner2, _ := startSignalingPeer(t, ctx, ownerPriv, relay.URL, 0, 0, 0)
	_, owner2LinkRef, err := owner2.GetChildBus().AddDirective(
		ctx,
		link.NewEstablishLinkWithPeer(owner2.GetPeerID(), device.GetPeerID()),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer owner2LinkRef.Release()

	// Verify the restarted Owner reaches the Device quickly once the Device times
	// out its silent signaling socket and reconnects.
	relinkCtx, relinkCancel := context.WithTimeout(ctx, 5*time.Second)
	defer relinkCancel()
	if err := probePeerStream(relinkCtx, owner2, device, probeProto); err != nil {
		t.Fatalf("owner2-to-device relink probe failed: %v", err)
	}
}
