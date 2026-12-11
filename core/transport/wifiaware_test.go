package transport_test

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	"github.com/sirupsen/logrus"
)

// TestSessionTransportReadyNotBlockedByUnsupportedWiFiAware verifies that a
// SessionTransport with an unsupported Wi-Fi Aware driver reaches Ready()
// immediately without blocking or failing.
func TestSessionTransportReadyNotBlockedByUnsupportedWiFiAware(t *testing.T) {
	// Start a SessionTransport with the platform default (unsupported on non-NAN hosts)
	// or an explicitly unsupported driver.
	le := logrus.NewEntry(logrus.New())
	ctx, _, st := newTestSessionTransport(
		t,
		"",
		transport.WithWiFiAwareDriver(wifiaware.NewDefaultDriver(le)),
	)
	readyCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	go func() { _ = st.Execute(ctx) }()
	if err := st.AwaitReady(readyCtx); err != nil {
		t.Fatalf("SessionTransport.AwaitReady failed with unsupported wifiaware driver: %v", err)
	}
}

// TestSessionTransportWiFiAwarePathLocalRangeDropAndReauthorize exercises the
// full NearbyLink lifecycle on SessionTransport over SimRadio: automatic
// PathLocal discovery, stream sync, range-drop recovery, and instant
// Reauthorize teardown on revocation.
func TestSessionTransportWiFiAwarePathLocalRangeDropAndReauthorize(t *testing.T) {
	// Create a shared Space rendezvous key and two simulated NAN drivers.
	radio := wifiaware.NewSimRadio()
	drvA := radio.NewDriver("sessionA")
	drvB := radio.NewDriver("sessionB")
	t.Cleanup(func() {
		_ = drvA.Close()
		_ = drvB.Close()
	})
	spaceKey := bytes.Repeat([]byte{0x77}, 32)
	entries := []rendezvous.Entry{{Scope: rendezvous.ScopeSpace, ID: "space-wa-e2e", Key: spaceKey}}
	setA := rendezvous.NewSet()
	setB := rendezvous.NewSet()
	now := time.Now()
	setA.Rebuild(now, entries)
	setB.Rebuild(now, entries)

	// Gate peerA with a revocable authorizer and start both SessionTransports.
	var allowPeerB atomic.Bool
	allowPeerB.Store(true)
	authA := transport.WithPeerAuthorizer(func(_ context.Context, remote peer.ID) error {
		if !allowPeerB.Load() {
			return errors.New("peer revoked")
		}
		return nil
	})
	allowAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	ctx, _, peerA := newTestSessionTransport(
		t, "", authA,
		transport.WithLocalTransport(noLocalTransport),
		transport.WithRendezvousSet(setA),
		transport.WithWiFiAwareDriver(drvA),
		transport.WithWiFiAwareCooldown(50*time.Millisecond),
	)
	_, _, peerB := newTestSessionTransport(
		t, "", allowAll,
		transport.WithLocalTransport(noLocalTransport),
		transport.WithRendezvousSet(setB),
		transport.WithWiFiAwareDriver(drvB),
		transport.WithWiFiAwareCooldown(50*time.Millisecond),
	)
	for _, st := range []*transport.SessionTransport{peerA, peerB} {
		go func() { _ = st.Execute(ctx) }()
		if err := st.AwaitReady(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Wait for automatic PathLocal link establishment and verify stream echo.
	waitPeerPathLocal(ctx, t, peerA, peerB.GetPeerID(), 10*time.Second)
	const echoProto = protocol.ID("test/wifiaware-echo/1")
	releaseEcho, err := peerB.ServeAuthorized(echoProto, echoStreamHandler{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseEcho()
	verifyEchoOverPathLocal(ctx, t, peerA, peerB.GetPeerID(), echoProto, []byte("sync-over-nan"))

	// Simulate range drop, verify link drops, then return to range and verify recovery.
	radio.SetInRange(drvA, drvB, false)
	allowPeerB.Store(false)
	peerA.Reauthorize(ctx)
	waitPeerUnlinked(ctx, t, peerA, peerB.GetPeerID(), 5*time.Second)
	allowPeerB.Store(true)
	time.Sleep(80 * time.Millisecond)
	radio.SetInRange(drvA, drvB, true)
	waitPeerPathLocal(ctx, t, peerA, peerB.GetPeerID(), 10*time.Second)
	verifyEchoOverPathLocal(ctx, t, peerA, peerB.GetPeerID(), echoProto, []byte("recovered-over-nan"))

	// Revoke peerB while in range and verify Reauthorize tears down PathLocal immediately.
	allowPeerB.Store(false)
	peerA.Reauthorize(ctx)
	waitPeerUnlinked(ctx, t, peerA, peerB.GetPeerID(), 5*time.Second)
}

// noLocalTransport attaches a process-local transport that exposes no links.
// Setting one keeps the rendezvous set from also starting LAN mDNS discovery,
// so Wi-Fi Aware's PathLocal link is the only path between the peers: a LAN
// link next to it would let a stream open on whichever link its directive
// reported first.
func noLocalTransport(context.Context, *logrus.Entry, bus.Bus, peer.ID) (*transport_controller.Controller, func(), error) {
	return nil, func() {}, nil
}

// verifyEchoOverPathLocal opens a stream on peerA to remote, asserts the
// selected link reports link.PathLocal, and verifies an echo round-trip.
func verifyEchoOverPathLocal(
	ctx context.Context,
	t *testing.T,
	st *transport.SessionTransport,
	remote peer.ID,
	proto protocol.ID,
	msg []byte,
) {
	t.Helper()
	ms, rel, err := link.OpenStreamWithPeerEx(
		ctx, st.GetChildBus(), proto, st.GetPeerID(), remote, 0, stream.OpenOpts{},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	defer ms.GetStream().Close()
	if got := link.GetPath(ms.GetLink()); got != link.PathLocal {
		t.Fatalf("stream link path = %v, want PathLocal", got)
	}
	assertStreamEcho(t, ms.GetStream(), msg)
}

// waitAnyLinkChange blocks until any channel in waits closes or ctx ends.
func waitAnyLinkChange(ctx context.Context, waits []<-chan struct{}) error {
	// Combine multiple wait channels into one merged notification channel.
	if len(waits) == 0 {
		// //gostyle:timer external
		timer := time.NewTimer(25 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	done := make(chan struct{})
	merged := make(chan struct{}, 1)
	for _, ch := range waits {
		go func(c <-chan struct{}) {
			select {
			case <-c:
				select {
				case merged <- struct{}{}:
				default:
				}
			case <-done:
			}
		}(ch)
	}
	defer close(done)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-merged:
		return nil
	}
}

// waitPeerPathLocal waits until st reports a live PathLocal link to remote.
func waitPeerPathLocal(ctx context.Context, t *testing.T, st *transport.SessionTransport, remote peer.ID, timeout time.Duration) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		if path, ok := st.PeerPath(remote); ok && path == link.PathLocal {
			return
		}
		_, waits := st.GetLinkSnapshotsWithWait()
		if err := waitAnyLinkChange(waitCtx, waits); err != nil {
			t.Fatalf("timed out waiting for PathLocal link from %s to %s", st.GetPeerID(), remote)
		}
	}
}

// waitPeerUnlinked waits until st holds no live link to remote.
func waitPeerUnlinked(ctx context.Context, t *testing.T, st *transport.SessionTransport, remote peer.ID, timeout time.Duration) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		if _, ok := st.PeerPath(remote); !ok {
			return
		}
		_, waits := st.GetLinkSnapshotsWithWait()
		if err := waitAnyLinkChange(waitCtx, waits); err != nil {
			t.Fatalf("timed out waiting for link teardown from %s to %s", st.GetPeerID(), remote)
		}
	}
}
