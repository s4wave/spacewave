//go:build !js && !tinygo

package lan

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/common/dialrace"
	"github.com/sirupsen/logrus"
	"golang.org/x/net/dns/dnsmessage"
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
) (*Controller, rendezvous.Keys, rendezvous.Token, []byte) {
	t.Helper()

	// Build the token set with one space scope and mint its beacon parts.
	set := rendezvous.NewSet()
	set.Rebuild(time.Now(), []rendezvous.Entry{{Scope: rendezvous.ScopeSpace, ID: "space-test", Key: key}})
	keys, err := rendezvous.DeriveKeys(key)
	if err != nil {
		t.Fatal(err)
	}
	token := rendezvous.TokenAt(keys.Token, rendezvous.EpochAt(time.Now()))
	hint, err := rendezvous.SealHint(keys.Hint, token, encodeHintPayload(testRemotePeer, 40001), make([]byte, 12))
	if err != nil {
		t.Fatal(err)
	}
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	c := NewController(logrus.NewEntry(log), set, local, 40000, dialer, linked, dialrace.NewGroup[peer.ID](dialrace.DefaultStagger))
	return c, keys, token, hint
}

// beaconRecord is one TXT record of a crafted mDNS response.
type beaconRecord struct {
	// name is the record's owner name.
	name string
	// txt is the record's strings.
	txt []string
}

// tokenRecord builds the TXT record a responder sends for one beacon.
func tokenRecord(token rendezvous.Token, hint []byte) beaconRecord {
	return beaconRecord{
		name: hex.EncodeToString(token[:]) + "." + ServiceType + "." + ServiceDomain + ".",
		txt:  []string{txtHintKey + "=" + base64.StdEncoding.EncodeToString(hint)},
	}
}

// packResponse packs one mDNS response carrying each record as an answer,
// plus an SRV additional advertising srvPort.
func packResponse(t *testing.T, records ...beaconRecord) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
	b.EnableCompression()
	if err := b.StartAnswers(); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		name := dnsmessage.MustNewName(r.name)
		h := dnsmessage.ResourceHeader{Name: name, Class: dnsmessage.ClassINET, TTL: 120}
		if err := b.TXTResource(h, dnsmessage.TXTResource{TXT: r.txt}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.StartAdditionals(); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		name := dnsmessage.MustNewName(r.name)
		h := dnsmessage.ResourceHeader{Name: name, Class: dnsmessage.ClassINET, TTL: 120}
		srv := dnsmessage.SRVResource{Port: srvPort, Target: dnsmessage.MustNewName("host.local.")}
		if err := b.SRVResource(h, srv); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// feedBeacon delivers one beacon from addr through the browse response parser.
func feedBeacon(t *testing.T, c *Controller, token rendezvous.Token, hint []byte, addr netip.Addr) {
	t.Helper()
	c.handleBrowseResponse(packResponse(t, tokenRecord(token, hint)), addr)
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
	feedBeacon(t, c, token, hint, netip.MustParseAddr("127.0.0.1"))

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
	feedBeacon(t, c, token, hint, netip.MustParseAddr("127.0.0.1"))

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
	feedBeacon(t, c, token, hint, netip.MustParseAddr("127.0.0.1"))

	// The higher peer never dials.
	assertNoDial(t, dialer)
}

// TestMatchBeaconRejectsStrangerToken checks a stranger's beacon never
// reaches a dial.
func TestMatchBeaconRejectsStrangerToken(t *testing.T) {
	// Derive a stranger's key and mint a token under it.
	strangerKeys, err := rendezvous.DeriveKeys(testSourceKey(2))
	if err != nil {
		t.Fatal(err)
	}
	strangerToken := rendezvous.TokenAt(strangerKeys.Token, rendezvous.EpochAt(time.Now()))

	// The stranger's beacon never matches the local table.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, _, _, hint := newTestController(t, testLowPeer, testSourceKey(1), dialer, &testLinked{})
	feedBeacon(t, c, strangerToken, hint, netip.MustParseAddr("127.0.0.1"))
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
	feedBeacon(t, c, token, hint, netip.MustParseAddr("127.0.0.1"))
	recvDial(t, dialer)
	feedBeacon(t, c, token, hint, netip.MustParseAddr("127.0.0.1"))
	assertNoDial(t, dialer)
}

// TestCooldownRefusesWhenFull checks the cooldown table stays bounded at 64
// entries by refusing new addresses while every entry is live, so a flood of
// spoofed addresses cannot buy a fresh dial for an address already tried, and
// admits new addresses again once entries expire.
func TestCooldownRefusesWhenFull(t *testing.T) {
	// Build one controller with an empty cooldown table.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, _, _, _ := newTestController(t, testLowPeer, testSourceKey(1), dialer, &testLinked{})

	// The first 64 distinct addresses within one window are allowed; the
	// rest are refused and the table never grows past 64.
	base := time.Now()
	for i := range 100 {
		addr := "10.0.0.1:" + strconv.Itoa(40000+i)
		allowed := c.cooldownAllow(addr, base.Add(time.Duration(i)*10*time.Millisecond))
		if allowed != (i < cooldownEntries) {
			t.Fatalf("address %d allowed=%v, want %v", i, allowed, i < cooldownEntries)
		}
		if len(c.cooldown) > cooldownEntries {
			t.Fatalf("cooldown table grew to %d entries, want <= %d", len(c.cooldown), cooldownEntries)
		}
	}

	// An address already tried stays held while the table is full.
	if c.cooldownAllow("10.0.0.1:40000", base.Add(time.Second)) {
		t.Fatal("address in cooldown was allowed again")
	}

	// Once the window passes, expired entries are dropped and a new address
	// is admitted.
	later := base.Add(dialCooldownDur + time.Second)
	if !c.cooldownAllow("10.0.0.1:41000", later) {
		t.Fatal("new address refused after every entry expired")
	}
	if len(c.cooldown) != 1 {
		t.Fatalf("cooldown table has %d entries after expiry, want 1", len(c.cooldown))
	}
}

// TestBrowseResponseIgnoresForeignRecords checks a response packed with
// foreign service names, stranger tokens, and junk hints keeps no state and
// dials only the one valid beacon, at the port sealed in its hint rather
// than the advertised SRV port.
func TestBrowseResponseIgnoresForeignRecords(t *testing.T) {
	// Build the local controller with dial workers running.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, _, token, hint := newTestController(t, testLowPeer, testSourceKey(1), dialer, &testLinked{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = c.dialPeerLoop(ctx) }()

	// Pack many hostile records around one valid beacon.
	var records []beaconRecord
	for i := range 40 {
		n := strconv.Itoa(i)
		records = append(records,
			beaconRecord{name: "inst" + n + "._other._udp.local.", txt: []string{"h=AAAA"}},
			beaconRecord{name: "inst" + n + "." + ServiceType + "." + ServiceDomain + ".", txt: []string{"h=" + n}},
		)
	}
	records = append(records, tokenRecord(token, hint))
	from := netip.MustParseAddr("127.0.0.1")
	c.handleBrowseResponse(packResponse(t, records...), from)

	// A query, as opposed to a response, is ignored.
	q, err := browseQuestion()
	if err != nil {
		t.Fatal(err)
	}
	c.handleBrowseResponse(q, from)

	// Exactly one dial lands, at the sealed port.
	d := recvDial(t, dialer)
	if d.address != "127.0.0.1:40001" {
		t.Fatalf("dialed %s, want 127.0.0.1:40001", d.address)
	}
	assertNoDial(t, dialer)
	if len(c.cooldown) != 1 {
		t.Fatalf("cooldown table has %d entries, want 1", len(c.cooldown))
	}
}

// TestMatchBeaconRejectsPublicAddrAndForeignToken verifies that a beacon
// pointing at a non-LAN public IP or replayed under a different epoch token
// is refused without dialing.
func TestMatchBeaconRejectsPublicAddrAndForeignToken(t *testing.T) {
	// Build a controller with one live scope and its current token/hint.
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, keys, token, hint := newTestController(t, testLowPeer, testSourceKey(1), dialer, &testLinked{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = c.dialPeerLoop(ctx) }()

	// A valid beacon paired with a public internet address is refused.
	feedBeacon(t, c, token, hint, netip.MustParseAddr("8.8.8.8"))
	assertNoDial(t, dialer)

	// A valid hint replayed under the next epoch's token is refused by AAD.
	nextToken := rendezvous.TokenAt(keys.Token, rendezvous.EpochAt(time.Now())+1)
	feedBeacon(t, c, nextToken, hint, netip.MustParseAddr("127.0.0.1"))
	assertNoDial(t, dialer)
}

// testSourceKey builds one 32-byte source key tagged by seed.
func testSourceKey(seed byte) []byte {
	key := make([]byte, 32)
	key[31] = seed
	return key
}

// gatedDialer records each dial and holds it until release closes.
type gatedDialer struct {
	// dials records each dialed peer and address.
	dials chan testDial
	// release unblocks every held dial.
	release chan struct{}
}

// DialPeerAddr records the dial, waits for release, and reports a link.
func (d *gatedDialer) DialPeerAddr(ctx context.Context, remote peer.ID, address string) (link.Link, error) {
	d.dials <- testDial{remote: remote, address: address}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-d.release:
		return nil, nil
	}
}

// TestDialPeerSkipsAddressOnceRaceLinks checks that two beacons for one peer at two
// interface addresses produce one dial: the remote sees every session from
// the same local socket and would close the older one as superseded.
func TestDialPeerSkipsAddressOnceRaceLinks(t *testing.T) {
	dialer := &gatedDialer{dials: make(chan testDial, 4), release: make(chan struct{})}
	c, _, _, _ := newTestController(t, testLowPeer, make([]byte, 32), dialer, &testLinked{})

	// Run both queued dials on two workers at once.
	ctx := t.Context()
	workersDone := make(chan struct{}, 2)
	for _, addr := range []string{"192.168.1.20:40001", "10.0.0.20:40001"} {
		go func() {
			c.dialPeer(ctx, dialRequest{remote: testRemotePeer, address: addr})
			workersDone <- struct{}{}
		}()
	}

	// One dial starts; the other worker waits for it rather than dialing.
	first := <-dialer.dials
	select {
	case d := <-dialer.dials:
		t.Fatalf("second concurrent dial of %s at %s while %s was in flight", d.remote, d.address, first.address)
	case <-time.After(100 * time.Millisecond):
	}

	// Once the first dial links the peer, the waiting worker skips its dial.
	close(dialer.release)
	for range 2 {
		<-workersDone
	}
	select {
	case d := <-dialer.dials:
		t.Fatalf("redialed linked peer %s at %s", d.remote, d.address)
	default:
	}
}

// TestDialPeerStaggersUnansweredAddress checks that a dial still in flight
// after the stagger lets the peer's next address start, so an unreachable
// first address cannot hold back a reachable one for dialTimeout.
func TestDialPeerStaggersUnansweredAddress(t *testing.T) {
	dialer := &gatedDialer{dials: make(chan testDial, 4), release: make(chan struct{})}
	c, _, _, _ := newTestController(t, testLowPeer, make([]byte, 32), dialer, &testLinked{})

	// Start two dials to one peer; neither answers until release.
	ctx := t.Context()
	workersDone := make(chan struct{}, 2)
	for _, addr := range []string{"192.168.1.20:40001", "10.0.0.20:40001"} {
		go func() {
			c.dialPeer(ctx, dialRequest{remote: testRemotePeer, address: addr})
			workersDone <- struct{}{}
		}()
	}

	// Both dials start, the second after the first has run the stagger.
	_ = recvDialGated(t, dialer)
	_ = recvDialGated(t, dialer)
	close(dialer.release)
	for range 2 {
		<-workersDone
	}
}

// recvDialGated returns the next dial a gatedDialer recorded or fails the test.
func recvDialGated(t *testing.T, dialer *gatedDialer) testDial {
	t.Helper()
	select {
	case d := <-dialer.dials:
		return d
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a dial")
		return testDial{}
	}
}

// TestIfaceCacheAndBrowseBackoff verifies that interface listing is cached
// until ifaceRefreshEvery and that browse intervals back off and reset cleanly.
func TestIfaceCacheAndBrowseBackoff(t *testing.T) {
	calls := 0
	ifaces := []net.Interface{{Index: 1, Name: "en0", Flags: net.FlagUp | net.FlagMulticast}}
	cache := &ifaceCache{
		listFn: func() ([]net.Interface, error) {
			calls++
			return ifaces, nil
		},
	}

	base := time.Unix(100, 0)
	got, changed := cache.get(base)
	if calls != 1 || !changed || len(got) != 1 {
		t.Fatalf("first get: calls=%d changed=%v len=%d", calls, changed, len(got))
	}
	if _, changed = cache.get(base.Add(ifaceRefreshEvery - time.Second)); calls != 1 || changed {
		t.Fatalf("cached get: calls=%d changed=%v", calls, changed)
	}
	if _, changed = cache.get(base.Add(ifaceRefreshEvery)); calls != 2 || changed {
		t.Fatalf("unchanged refresh: calls=%d changed=%v", calls, changed)
	}
	ifaces = append(ifaces, net.Interface{Index: 2, Name: "en1", Flags: net.FlagUp | net.FlagMulticast})
	if got, changed = cache.get(base.Add(2 * ifaceRefreshEvery)); calls != 3 || !changed || len(got) != 2 {
		t.Fatalf("changed refresh: calls=%d changed=%v len=%d", calls, changed, len(got))
	}

	d := browseMinEvery
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second}
	for i, w := range want {
		d = nextBrowseDelay(d, false)
		if d != w {
			t.Fatalf("step %d: got %v want %v", i, d, w)
		}
	}
	if d = nextBrowseDelay(d, true); d != browseMinEvery {
		t.Fatalf("reset: got %v want %v", d, browseMinEvery)
	}
}
