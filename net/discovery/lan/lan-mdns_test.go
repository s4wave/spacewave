//go:build !js && !tinygo

package lan

import (
	"context"
	"encoding/base64"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"golang.org/x/net/dns/dnsmessage"
)

// TestLanMdnsAdvertisementAnswersAndLeaksNothing starts one controller on
// the real mDNS port, asks it for the spacewave service over unicast mDNS,
// and checks the answer carries the token, hint, and port with no cleartext
// peer ID, account ID, or space ID.
func TestLanMdnsAdvertisementAnswersAndLeaksNothing(t *testing.T) {
	// One controller advertises one space scope and one account scope on the real mDNS port.
	sourceKey := testSourceKey(4)
	accountKey := testSourceKey(5)
	local := testLowPeer
	dialer := &testDialer{dials: make(chan testDial, 4)}
	c, _, _, _ := newTestController(t, local, sourceKey, dialer, &testLinked{})
	c.set.Rebuild(time.Now(), []rendezvous.Entry{
		{Scope: rendezvous.ScopeSpace, ID: "space-test", Key: sourceKey},
		{Scope: rendezvous.ScopeAccount, ID: "account-test", Key: accountKey},
	})

	// Run the controller's advertisement until the query round ends.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	exited := make(chan error, 1)
	go func() { exited <- c.Execute(ctx) }()
	drained := false
	t.Cleanup(func() {
		cancel()
		if !drained {
			<-exited
		}
	})

	// Surface an early Execute failure for the diagnosis below.
	select {
	case err := <-exited:
		drained = true
		t.Fatalf("lan controller exited early: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	// Wait briefly for the mDNS server to bind and register the service.
	time.Sleep(200 * time.Millisecond)

	// Build one QU PTR query for the spacewave service type and multicast
	// it from an ephemeral socket, reading the unicast answer back.
	query := buildServiceBrowseQuery(t)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	remote := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	if _, err := conn.WriteTo(query, remote); err != nil {
		t.Fatal(err)
	}

	// Read one answer packet and keep its raw bytes for the privacy check.
	raw := make([]byte, 9000)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _, err := conn.ReadFrom(raw)
	if err != nil {
		t.Fatalf("no mDNS answer arrived: %v", err)
	}
	raw = raw[:n]

	// Parse the answer and collect its TXT records.
	txts := parseAnswerTXT(t, raw)
	if len(txts) == 0 {
		t.Fatal("mDNS answer carried no TXT record")
	}

	// No cleartext field carries the listen port: the TXT record has no port
	// entry and every SRV record carries the constant port.
	if port := txtValue(txts, "p"); port != "" {
		t.Fatalf("advertised TXT = %v, carries a cleartext port", txts)
	}
	for _, port := range srvPorts(t, raw) {
		if port != srvPort {
			t.Fatalf("advertised SRV port = %d, want the constant %d", port, srvPort)
		}
	}

	// The instance label is one of the live scopes' current tokens, read from
	// the PTR answer's target name.
	now := time.Now()
	wantSpaceToken := rendezvous.TokenAt(mustDeriveKeys(t, sourceKey).Token, rendezvous.EpochAt(now))
	wantAccountToken := rendezvous.TokenAt(mustDeriveKeys(t, accountKey).Token, rendezvous.EpochAt(now))
	gotToken, err := decodeToken(ptrTargetLabel(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	if gotToken != wantSpaceToken && gotToken != wantAccountToken {
		t.Fatalf("advertised token = %x, want %x or %x", gotToken, wantSpaceToken, wantAccountToken)
	}

	// The hint opens to the advertising peer ID.
	hintB64 := txtValue(txts, txtHintKey)
	if hintB64 == "" {
		t.Fatalf("advertised TXT = %v, want a hint entry", txts)
	}
	hintBytes, err := base64.StdEncoding.DecodeString(hintB64)
	if err != nil {
		t.Fatal(err)
	}
	set := rendezvous.NewSet()
	set.Rebuild(now, []rendezvous.Entry{
		{Scope: rendezvous.ScopeSpace, ID: "space-test", Key: sourceKey},
		{Scope: rendezvous.ScopeAccount, ID: "account-test", Key: accountKey},
	})
	entry, matched := set.Match(gotToken)
	if !matched {
		t.Fatal("advertised token did not match the set")
	}
	opened, ok := set.OpenHint(entry, gotToken, hintBytes)
	if !ok {
		t.Fatal("hint did not open under its advertised token")
	}
	gotPeer, gotPort, ok := decodeHintPayload(opened)
	if !ok || gotPeer != local || gotPort != 40000 {
		t.Fatalf("hint decoded = (%q, %d, %v), want (%q, 40000, true)", gotPeer, gotPort, ok, local)
	}

	// The captured frame carries no cleartext peer ID, account ID, or space ID.
	assertNoCleartextIdentity(t, raw, local.String(), "account-test", "space-test")
}

// buildServiceBrowseQuery packs one PTR question for the spacewave service.
func buildServiceBrowseQuery(t *testing.T) []byte {
	t.Helper()
	msg := dnsmessage.Message{
		ID: 0x1234, RecursionDesired: false,
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName("_spacewave._udp.local."),
			Type:  dnsmessage.TypePTR,
			Class: dnsmessage.ClassINET | dnsmessage.ClassINET, //nolint:staticcheck // QU bit set below.
		}},
	}
	// Ask for a unicast response (RFC 6762 section 6.7 legacy query).
	msg.Questions[0].Class |= 0x8000
	raw, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// parseAnswerTXT parses one mDNS response and returns its TXT entries.
func parseAnswerTXT(t *testing.T, raw []byte) []dnsmessage.TXTResource {
	t.Helper()
	var msg dnsmessage.Message
	if err := msg.Unpack(raw); err != nil {
		t.Fatalf("failed to unpack mDNS answer: %v", err)
	}
	var txts []dnsmessage.TXTResource
	for _, res := range append(slices.Clone(msg.Answers), msg.Additionals...) {
		if res.Header.Type != dnsmessage.TypeTXT {
			continue
		}
		txt, ok := res.Body.(*dnsmessage.TXTResource)
		if !ok {
			continue
		}
		txts = append(txts, *txt)
	}
	return txts
}

// txtValue returns the value of the first TXT string with key.
func txtValue(txts []dnsmessage.TXTResource, key string) string {
	for _, txt := range txts {
		for _, entry := range txt.TXT {
			if len(entry) > len(key)+1 && entry[:len(key)] == key && entry[len(key)] == '=' {
				return entry[len(key)+1:]
			}
		}
	}
	return ""
}

// ptrTargetLabel extracts the instance label from the first PTR answer.
func ptrTargetLabel(t *testing.T, raw []byte) string {
	t.Helper()
	var msg dnsmessage.Message
	if err := msg.Unpack(raw); err != nil {
		t.Fatalf("failed to unpack mDNS answer: %v", err)
	}
	for _, answer := range msg.Answers {
		if answer.Header.Type != dnsmessage.TypePTR {
			continue
		}
		ptr, ok := answer.Body.(*dnsmessage.PTRResource)
		if !ok {
			continue
		}
		// Strip the service and domain suffix from the target label.
		target := ptr.PTR.String()
		target = strings.TrimSuffix(target, "."+ServiceType+"."+ServiceDomain+".")
		return target
	}
	return ""
}

// mustDeriveKeys derives a source key's subkeys or fails the test.
func mustDeriveKeys(t *testing.T, src []byte) rendezvous.Keys {
	t.Helper()
	keys, err := rendezvous.DeriveKeys(src)
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// srvPorts returns the port of every SRV record in an mDNS answer.
func srvPorts(t *testing.T, raw []byte) []uint16 {
	t.Helper()
	var msg dnsmessage.Message
	if err := msg.Unpack(raw); err != nil {
		t.Fatal(err)
	}
	var ports []uint16
	for _, res := range append(msg.Answers, msg.Additionals...) {
		if srv, ok := res.Body.(*dnsmessage.SRVResource); ok {
			ports = append(ports, srv.Port)
		}
	}
	return ports
}

// assertNoCleartextIdentity fails when raw carries any of the cleartext
// identities a passive listener must never see.
func assertNoCleartextIdentity(t *testing.T, raw []byte, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if id != "" && bytesContains(raw, []byte(id)) {
			t.Fatalf("captured mDNS frame leaks cleartext %q", id)
		}
	}
}

// bytesContains reports whether b contains sub.
func bytesContains(b, sub []byte) bool {
	for i := 0; i+len(sub) <= len(b); i++ {
		match := true
		for j := range sub {
			if b[i+j] != sub[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
