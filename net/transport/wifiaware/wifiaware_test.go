package wifiaware_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	"github.com/sirupsen/logrus"
)

// testLinkTracker records active PathLocal links for wifiaware unit tests.
type testLinkTracker struct {
	mtx   sync.Mutex
	links map[peer.ID]link.Link
	added chan link.Link
	lost  chan link.Link
}

// newTestLinkTracker constructs an empty testLinkTracker.
func newTestLinkTracker() *testLinkTracker {
	return &testLinkTracker{
		links: make(map[peer.ID]link.Link),
		added: make(chan link.Link, 16),
		lost:  make(chan link.Link, 16),
	}
}

// HandleLinkEstablished records lnk and notifies added.
func (tr *testLinkTracker) HandleLinkEstablished(lnk link.Link) {
	tr.mtx.Lock()
	tr.links[lnk.GetRemotePeer()] = lnk
	tr.mtx.Unlock()
	select {
	case tr.added <- lnk:
	default:
	}
}

// HandleLinkLost removes lnk and notifies lost.
func (tr *testLinkTracker) HandleLinkLost(lnk link.Link) {
	tr.mtx.Lock()
	if cur, ok := tr.links[lnk.GetRemotePeer()]; ok && cur.GetUUID() == lnk.GetUUID() {
		delete(tr.links, lnk.GetRemotePeer())
	}
	tr.mtx.Unlock()
	select {
	case tr.lost <- lnk:
	default:
	}
}

// PeerPath reports the path class of the active link to remote, if any.
func (tr *testLinkTracker) PeerPath(remote peer.ID) (link.Path, bool) {
	tr.mtx.Lock()
	defer tr.mtx.Unlock()
	lnk, ok := tr.links[remote]
	if !ok {
		return link.PathUnknown, false
	}
	return link.GetPath(lnk), true
}

// directPeerDialer adapts *wifiaware.Transport to wifiaware.PeerDialer.
type directPeerDialer struct {
	tpt *wifiaware.Transport
}

// DialPeerAddr dials peerID at address on tpt.
func (d directPeerDialer) DialPeerAddr(ctx context.Context, peerID peer.ID, address string) (link.Link, error) {
	lnk, _, err := d.tpt.DialPeer(ctx, peerID, address)
	return lnk, err
}

// newTestKeyAndPeer generates an Ed25519 private key and its peer ID.
func newTestKeyAndPeer(t *testing.T) (crypto.PrivKey, peer.ID) {
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return priv, id
}

// TestUnsupportedDriverReturnsErrUnsupported verifies non-Linux builds return
// ErrUnsupported immediately without blocking.
func TestUnsupportedDriverReturnsErrUnsupported(t *testing.T) {
	// Skip when running on Linux with actual NAN hardware.
	if runtime.GOOS == "linux" {
		t.Skip("default driver is LinuxDriver on linux")
	}

	// Verify every default driver method returns ErrUnsupported.
	le := logrus.NewEntry(logrus.New())
	drv := wifiaware.NewDefaultDriver(le)
	ctx := t.Context()
	if err := drv.Available(ctx); !errors.Is(err, wifiaware.ErrUnsupported) {
		t.Fatalf("Available() = %v, want ErrUnsupported", err)
	}
	if _, err := drv.Start(ctx); !errors.Is(err, wifiaware.ErrUnsupported) {
		t.Fatalf("Start() = %v, want ErrUnsupported", err)
	}
	if _, err := drv.Publish(ctx, wifiaware.ServiceSpec{ServiceName: wifiaware.ServiceName}); !errors.Is(err, wifiaware.ErrUnsupported) {
		t.Fatalf("Publish() = %v, want ErrUnsupported", err)
	}
	if _, err := drv.Subscribe(ctx, wifiaware.ServiceName, func(wifiaware.DiscoveredPeer) {}); !errors.Is(err, wifiaware.ErrUnsupported) {
		t.Fatalf("Subscribe() = %v, want ErrUnsupported", err)
	}
	if _, err := drv.OpenDataPath(ctx, "peer"); !errors.Is(err, wifiaware.ErrUnsupported) {
		t.Fatalf("OpenDataPath() = %v, want ErrUnsupported", err)
	}

	// Verify NewTransport propagates ErrUnsupported cleanly.
	priv, _ := newTestKeyAndPeer(t)
	if _, err := wifiaware.NewTransport(ctx, le, priv, nil, nil, 0, drv, nil); !errors.Is(err, wifiaware.ErrUnsupported) {
		t.Fatalf("NewTransport() = %v, want ErrUnsupported", err)
	}
}

// TestServiceInfoEncodingAndPrivacy verifies rendezvous beacons carry no
// cleartext peer ID and round-trip cleanly alongside pairing beacons.
func TestServiceInfoEncodingAndPrivacy(t *testing.T) {
	// Mint a rotating-HMAC rendezvous beacon and verify no cleartext peer ID leaks.
	_, pid := newTestKeyAndPeer(t)
	set := rendezvous.NewSet()
	now := time.Now()
	set.Rebuild(now, []rendezvous.Entry{{
		Scope: rendezvous.ScopeSpace,
		ID:    "space-1",
		Key:   bytes.Repeat([]byte{0xab}, 32),
	}})
	beacons := set.Advertise(wifiaware.EncodeRendezvousPayload(41234, pid), now)
	if len(beacons) != 1 {
		t.Fatalf("got %d beacons, want 1", len(beacons))
	}
	info, err := wifiaware.EncodeRendezvousServiceInfo(beacons[0])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(info, []byte(pid)) || bytes.Contains(info, []byte(pid.String())) {
		t.Fatal("rendezvous service info leaked cleartext peer ID")
	}

	// Decode the service info, match token, and open the authenticated payload.
	tok, hint, err := wifiaware.DecodeRendezvousServiceInfo(info)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := set.Match(tok)
	if !ok {
		t.Fatal("token did not match rendezvous set")
	}
	payload, ok := set.OpenHintForToken(entry, tok, hint)
	if !ok {
		t.Fatal("failed to open token-bound hint")
	}
	port, gotPeer, err := wifiaware.DecodeRendezvousPayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	if port != 41234 || gotPeer != pid {
		t.Fatalf("decoded (%d, %s), want (41234, %s)", port, gotPeer, pid)
	}

	// Round-trip a pairing beacon payload.
	pairInfo, err := wifiaware.EncodePairingServiceInfo(wifiaware.PairingAdvertisement{
		Role:   wifiaware.PairingRoleOffer,
		Port:   42001,
		PeerID: pid,
	})
	if err != nil {
		t.Fatal(err)
	}
	adv, err := wifiaware.DecodePairingServiceInfo(pairInfo)
	if err != nil {
		t.Fatal(err)
	}
	if adv.Role != wifiaware.PairingRoleOffer || adv.Port != 42001 || adv.PeerID != pid {
		t.Fatalf("decoded pairing adv = %+v", adv)
	}
}

// TestPairingBeaconTimeoutAndGating proves that pairing beacons are off by
// default, time out automatically, and withdraw their NAN publication on exit.
func TestPairingBeaconTimeoutAndGating(t *testing.T) {
	// Verify the default hard timeout constant is 10 minutes and no beacon is active initially.
	if wifiaware.PairingBeaconTimeout != 10*time.Minute {
		t.Fatalf("PairingBeaconTimeout = %v, want 10m", wifiaware.PairingBeaconTimeout)
	}
	radio := wifiaware.NewSimRadio()
	drv := radio.NewDriver("solo")
	defer func() { _ = drv.Close() }()
	if got := drv.ActivePublications(wifiaware.PairingServiceName); got != 0 {
		t.Fatalf("ActivePublications before beacon = %d, want 0", got)
	}

	// Run a bounded pairing beacon with no peer nearby and expect ErrPairingBeaconTimeout.
	le := logrus.NewEntry(logrus.New())
	priv, _ := newTestKeyAndPeer(t)
	_, err := wifiaware.RunPairingBeacon(t.Context(), le, wifiaware.PairingBeaconConfig{
		Driver:  drv,
		PrivKey: priv,
		Role:    wifiaware.PairingRoleOffer,
		Timeout: 120 * time.Millisecond,
	})
	if !errors.Is(err, wifiaware.ErrPairingBeaconTimeout) {
		t.Fatalf("RunPairingBeacon() = %v, want ErrPairingBeaconTimeout", err)
	}
	if got := drv.ActivePublications(wifiaware.PairingServiceName); got != 0 {
		t.Fatalf("ActivePublications after timeout = %d, want 0", got)
	}
}

// TestPairingBeaconDirectHandoff proves two nearby simulated peers establish an
// authenticated PathLocal QUIC link and immediately cancel both pairing beacons.
func TestPairingBeaconDirectHandoff(t *testing.T) {
	// Create two simulated NAN peers with independent identities.
	radio := wifiaware.NewSimRadio()
	drvA := radio.NewDriver("offerer")
	drvB := radio.NewDriver("joiner")
	defer func() {
		_ = drvA.Close()
		_ = drvB.Close()
	}()
	privA, peerA := newTestKeyAndPeer(t)
	privB, peerB := newTestKeyAndPeer(t)
	le := logrus.NewEntry(logrus.New())

	// Run complementary offer and join pairing beacons concurrently.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type res struct {
		pl  *wifiaware.PairingLink
		err error
	}
	chA := make(chan res, 1)
	chB := make(chan res, 1)
	go func() {
		pl, err := wifiaware.RunPairingBeacon(ctx, le, wifiaware.PairingBeaconConfig{
			Driver:  drvA,
			PrivKey: privA,
			Role:    wifiaware.PairingRoleOffer,
			Timeout: 5 * time.Second,
		})
		chA <- res{pl: pl, err: err}
	}()
	go func() {
		pl, err := wifiaware.RunPairingBeacon(ctx, le, wifiaware.PairingBeaconConfig{
			Driver:  drvB,
			PrivKey: privB,
			Role:    wifiaware.PairingRoleJoin,
			Timeout: 5 * time.Second,
		})
		chB <- res{pl: pl, err: err}
	}()

	// Collect both PathLocal links and verify remote identities and cleanup.
	resA := <-chA
	if resA.err != nil {
		t.Fatalf("offerer pairing beacon failed: %v", resA.err)
	}
	defer resA.pl.Release()
	resB := <-chB
	if resB.err != nil {
		t.Fatalf("joiner pairing beacon failed: %v", resB.err)
	}
	defer resB.pl.Release()
	if resA.pl.RemotePeerID != peerB || resB.pl.RemotePeerID != peerA {
		t.Fatalf("remote peers = (%s, %s), want (%s, %s)", resA.pl.RemotePeerID, resB.pl.RemotePeerID, peerB, peerA)
	}
	if link.GetPath(resA.pl.Link) != link.PathLocal || link.GetPath(resB.pl.Link) != link.PathLocal {
		t.Fatalf("paths = (%v, %v), want PathLocal", link.GetPath(resA.pl.Link), link.GetPath(resB.pl.Link))
	}
	if drvA.ActivePublications(wifiaware.PairingServiceName) != 0 || drvB.ActivePublications(wifiaware.PairingServiceName) != 0 {
		t.Fatal("pairing beacon publications were not canceled after link establishment")
	}

	// Verify bidirectional QUIC stream traffic over the PathLocal pairing link.
	msg := []byte("nearby-sas-handshake")
	go func() {
		strm, _, err := resA.pl.Link.AcceptStream()
		if err != nil {
			return
		}
		defer strm.Close()
		_, _ = io.Copy(strm, strm)
	}()
	strm, err := resB.pl.Link.OpenStream(stream.OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer strm.Close()
	if _, err := strm.Write(msg); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(strm, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("echo = %q, want %q", got, msg)
	}
}

// TestSimDiscoveryAndRangeDropRecovery verifies automatic PathLocal link
// establishment via rotating-HMAC discovery and automatic recovery after a
// range drop.
func TestSimDiscoveryAndRangeDropRecovery(t *testing.T) {
	// Configure two simulated peers sharing one Space rendezvous key.
	radio := wifiaware.NewSimRadio()
	drvA := radio.NewDriver("peerA")
	drvB := radio.NewDriver("peerB")
	defer func() {
		_ = drvA.Close()
		_ = drvB.Close()
	}()
	privA, peerA := newTestKeyAndPeer(t)
	privB, peerB := newTestKeyAndPeer(t)
	spaceKey := bytes.Repeat([]byte{0x55}, 32)
	setA := rendezvous.NewSet()
	setB := rendezvous.NewSet()
	now := time.Now()
	entries := []rendezvous.Entry{{Scope: rendezvous.ScopeSpace, ID: "space-nan", Key: spaceKey}}
	setA.Rebuild(now, entries)
	setB.Rebuild(now, entries)

	// Start both Wi-Fi Aware transports and discovery controllers.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	trackA := newTestLinkTracker()
	trackB := newTestLinkTracker()
	tptA, err := wifiaware.NewTransport(ctx, le, privA, trackA, nil, 0, drvA, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tptA.Close() }()
	tptB, err := wifiaware.NewTransport(ctx, le, privB, trackB, nil, 0, drvB, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tptB.Close() }()
	go func() { _ = tptA.Execute(ctx) }()
	go func() { _ = tptB.Execute(ctx) }()

	// Start rotating-HMAC NAN discovery on both peers.
	portA := uint16(tptA.LocalAddr().(*net.UDPAddr).Port) //nolint:gosec // test port
	portB := uint16(tptB.LocalAddr().(*net.UDPAddr).Port) //nolint:gosec // test port
	discA := wifiaware.NewDiscoveryController(le, drvA, setA, peerA, portA, directPeerDialer{tpt: tptA}, trackA)
	discB := wifiaware.NewDiscoveryController(le, drvB, setB, peerB, portB, directPeerDialer{tpt: tptB}, trackB)
	discA.SetDialCooldown(50 * time.Millisecond)
	discB.SetDialCooldown(50 * time.Millisecond)
	go func() { _ = discA.Execute(ctx) }()
	go func() { _ = discB.Execute(ctx) }()

	// Wait for automatic PathLocal link establishment.
	var firstLinkA link.Link
	select {
	case firstLinkA = <-trackA.added:
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial PathLocal link")
	}
	if link.GetPath(firstLinkA) != link.PathLocal {
		t.Fatalf("initial link path = %v, want PathLocal", link.GetPath(firstLinkA))
	}

	// Simulate range drop: move out of range and drop the active link.
	radio.SetInRange(drvA, drvB, false)
	_ = firstLinkA.Close()
	select {
	case <-trackA.lost:
	case <-ctx.Done():
		t.Fatal("timed out waiting for link loss on range drop")
	}
	if _, err := drvA.OpenDataPath(ctx, drvB.PeerHandle()); !errors.Is(err, wifiaware.ErrPeerOutOfRange) {
		t.Fatalf("OpenDataPath while out of range = %v, want ErrPeerOutOfRange", err)
	}

	// Bring peers back into range and verify automatic PathLocal recovery.
	time.Sleep(80 * time.Millisecond)
	radio.SetInRange(drvA, drvB, true)
	select {
	case recovered := <-trackA.added:
		if link.GetPath(recovered) != link.PathLocal {
			t.Fatalf("recovered link path = %v, want PathLocal", link.GetPath(recovered))
		}
		if recovered.GetUUID() == firstLinkA.GetUUID() {
			t.Fatal("expected a newly established PathLocal link after range recovery")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for PathLocal recovery after returning in range")
	}
}

// _ is a type assertion.
var _ transport.TransportHandler = (*testLinkTracker)(nil)
