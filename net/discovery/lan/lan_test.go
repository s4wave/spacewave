//go:build !js && !tinygo

package lan

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pion/mdns/v2"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// testDialer records each dial a controller makes.
type testDialer struct {
	// dials records each dialed peer and address.
	dials chan testDial
}

// testDial is one recorded dial attempt.
type testDial struct {
	// remote is the dialed peer.
	remote peer.ID
	// address is the dialed address.
	address string
}

// DialPeerAddr records the dial and returns no link.
func (d *testDialer) DialPeerAddr(_ context.Context, remote peer.ID, address string) (link.Link, error) {
	d.dials <- testDial{remote: remote, address: address}
	return nil, nil
}

// testLinked reports one fixed live path class for every peer.
type testLinked struct {
	// path is the reported path class.
	path link.Path
	// linked reports whether any link exists.
	linked bool
}

// PeerPath reports the fixed path state.
func (l *testLinked) PeerPath(peer.ID) (link.Path, bool) {
	return l.path, l.linked
}

// Test peer IDs are well-formed multihashes, since matchBeacon validates the
// hinted ID. Byte order decides which side dials: testLowPeer sorts below
// testRemotePeer (identity code 0x00 < sha256 code 0x12) and dials it, and
// testHighPeer sorts above it and waits to be dialed.
var (
	testRemotePeer = peer.ID("\x12\x20" + strings.Repeat("r", 32))
	testLowPeer    = peer.ID("\x00\x03aaa")
	testHighPeer   = peer.ID("\x12\x20" + strings.Repeat("z", 32))
)

// newTestController builds one controller with a rebuilt token set holding a
// single scope source key, and the remote peer's beacon parts.
func newTestController(
	t *testing.T,
	local peer.ID,
	key []byte,
	dialer PeerDialer,
	linked LinkedPeers,
) (*Controller, []byte, rendezvous.Token, []byte) {
	t.Helper()

	// Build the token set with one space scope and mint its beacon parts.
	set := rendezvous.NewSet()
	set.Rebuild(time.Now(), []rendezvous.Entry{{Scope: rendezvous.ScopeSpace, ID: "space-test", Key: key}})
	discoveryKey, err := rendezvous.DeriveKey(key)
	if err != nil {
		t.Fatal(err)
	}
	token := rendezvous.TokenAt(discoveryKey, rendezvous.EpochAt(time.Now()))
	hint, err := rendezvous.SealHint(discoveryKey, []byte(testRemotePeer), make([]byte, 12))
	if err != nil {
		t.Fatal(err)
	}
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	c := NewController(logrus.NewEntry(log), set, local, 40000, dialer, linked)
	return c, discoveryKey, token, hint
}

// beaconEvent builds one mDNS service event labeled by the token and
// carrying the remote peer's hint and port.
func beaconEvent(token rendezvous.Token, hint []byte, addr netip.Addr) mdns.ServiceEvent {
	return mdns.ServiceEvent{
		Instance: mdns.ServiceInstance{
			Instance: hex.EncodeToString(token[:]),
			Text: []mdns.TXTEntry{
				mdns.NewTXTString(txtPortKey, "40001"),
				mdns.NewTXTString(txtHintKey, base64.StdEncoding.EncodeToString(hint)),
			},
		},
		Addr: addr,
	}
}

// assertNoDial fails the test when the dialer recorded a dial.
func assertNoDial(t *testing.T, dialer *testDialer) {
	t.Helper()
	select {
	case d := <-dialer.dials:
		t.Fatalf("unexpected dial of %s at %s", d.remote, d.address)
	default:
	}
}

// recvDial returns the next recorded dial or fails the test.
func recvDial(t *testing.T, dialer *testDialer) testDial {
	t.Helper()
	select {
	case d := <-dialer.dials:
		return d
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a dial")
		return testDial{}
	}
}

// TestMatchBeaconDialsUnlinkedPeer checks a matched beacon for an unlinked
// peer queues exactly one dial at the discovered address.
func TestMatchBeaconDialsUnlinkedPeer(t *testing.T) {
	// Build the local controller with no live links.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, _, token, hint := newTestController(t, testLowPeer, testSourceKey(1), dialer, &testLinked{})

	// Run the dial workers, then feed one matched beacon through.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = c.dialPeerLoop(ctx) }()
	c.handleBeacon(ctx, beaconEvent(token, hint, netip.MustParseAddr("127.0.0.1")))

	// The dial lands at the discovered address with the hinted peer.
	d := recvDial(t, dialer)
	if d.remote != testRemotePeer {
		t.Fatalf("dialed %s, want %s", d.remote, testRemotePeer)
	}
	if d.address != "127.0.0.1:40001" {
		t.Fatalf("dialed %s, want 127.0.0.1:40001", d.address)
	}
}

// TestMatchBeaconSkipsLinkedPeer checks a peer already linked at LAN rank
// or better is never dialed again.
func TestMatchBeaconSkipsLinkedPeer(t *testing.T) {
	// Build the local controller that already reaches every peer on LAN.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	linked := &testLinked{path: link.PathLAN, linked: true}
	c, _, token, hint := newTestController(t, testLowPeer, testSourceKey(1), dialer, linked)

	// One matched beacon arrives for the already-linked peer.
	c.handleBeacon(t.Context(), beaconEvent(token, hint, netip.MustParseAddr("127.0.0.1")))

	// No dial happens for a peer already reached at LAN rank.
	assertNoDial(t, dialer)
}

// TestMatchBeaconHigherPeerDoesNotDial checks the side with the higher peer
// ID leaves the dial to the lower side.
func TestMatchBeaconHigherPeerDoesNotDial(t *testing.T) {
	// The local peer sorts above the hinted remote peer.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, _, token, hint := newTestController(t, testHighPeer, testSourceKey(1), dialer, &testLinked{})

	// One matched beacon arrives for the lower-sorted remote peer.
	c.handleBeacon(t.Context(), beaconEvent(token, hint, netip.MustParseAddr("127.0.0.1")))

	// The higher peer never dials.
	assertNoDial(t, dialer)
}

// TestMatchBeaconRejectsStrangerToken checks a stranger's beacon never
// reaches a dial.
func TestMatchBeaconRejectsStrangerToken(t *testing.T) {
	// Derive a stranger's key and mint a token under it.
	strangerKey, err := rendezvous.DeriveKey(testSourceKey(2))
	if err != nil {
		t.Fatal(err)
	}
	strangerToken := rendezvous.TokenAt(strangerKey, rendezvous.EpochAt(time.Now()))

	// The stranger's beacon never matches the local table.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, _, _, hint := newTestController(t, testLowPeer, testSourceKey(1), dialer, &testLinked{})
	c.handleBeacon(t.Context(), beaconEvent(strangerToken, hint, netip.MustParseAddr("127.0.0.1")))
	assertNoDial(t, dialer)
}

// TestMatchBeaconCooldown checks a repeated beacon for the same address does
// not dial twice within the cooldown window.
func TestMatchBeaconCooldown(t *testing.T) {
	// Build the local controller with workers running.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, _, token, hint := newTestController(t, testLowPeer, testSourceKey(1), dialer, &testLinked{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = c.dialPeerLoop(ctx) }()

	// The first beacon dials; the immediate repeat does not.
	c.handleBeacon(ctx, beaconEvent(token, hint, netip.MustParseAddr("127.0.0.1")))
	recvDial(t, dialer)
	c.handleBeacon(ctx, beaconEvent(token, hint, netip.MustParseAddr("127.0.0.1")))
	assertNoDial(t, dialer)
}

// _ keeps the strconv import for the TXT index keys.
var _ = strconv.Itoa

// testSourceKey builds one 32-byte source key tagged by seed.
func testSourceKey(seed byte) []byte {
	key := make([]byte, 32)
	key[31] = seed
	return key
}
