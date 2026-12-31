package dnssd

import (
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// testType is the service type the tests browse.
const testType = "_ipp._tcp"

// testInstance is a full service name with spaces, as printers use.
const testInstance = "Office Printer._ipp._tcp.local."

// testHost is the host name the test records reference.
const testHost = "printer.local."

// record builds one resource with a one-minute TTL.
func record(name string, body dnsmessage.ResourceBody) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name), Class: dnsmessage.ClassINET, TTL: 60},
		Body:   body,
	}
}

// pointer returns the PTR record that announces instance.
func pointer(instance string) dnsmessage.Resource {
	return record(testType+".local.", &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(instance)})
}

// location returns the SRV record that puts testInstance on testHost.
func location() dnsmessage.Resource {
	return record(testInstance, &dnsmessage.SRVResource{Port: 631, Target: dnsmessage.MustNewName(testHost)})
}

// attributes returns the TXT record of testInstance.
func attributes() dnsmessage.Resource {
	return record(testInstance, &dnsmessage.TXTResource{TXT: []string{"txtvers=1", "RP=ipp/print", "rp=ignored"}})
}

// address returns the A record of testHost.
func address(addr string) dnsmessage.Resource {
	return record(testHost, &dnsmessage.AResource{A: netip.MustParseAddr(addr).As4()})
}

// response packs a response with one answer and the rest as additional records.
func response(t *testing.T, records ...dnsmessage.Resource) []byte {
	t.Helper()
	msg := dnsmessage.Message{Header: dnsmessage.Header{Response: true}, Answers: records[:1], Additionals: records[1:]}
	packet, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return packet
}

// TestBrowserResolvesOnePacket verifies that the packet a printer sends, with
// record types the browser does not read, resolves its service at once.
func TestBrowserResolvesOnePacket(t *testing.T) {
	// Answer with every record, among them an NSEC record.
	b, now := newBrowser(testType), time.Unix(100, 0)
	nsec := record(testHost, &dnsmessage.UnknownResource{Type: 47, Data: []byte{0}})
	b.handle(response(t, pointer(testInstance), nsec, location(), attributes(), address("192.168.1.20")), now)

	// Check the resolved service and that nothing more is asked.
	want := &Service{
		Instance: "Office Printer",
		Host:     "printer.local",
		Port:     631,
		Addrs:    []netip.Addr{netip.MustParseAddr("192.168.1.20")},
		TXT:      map[string]string{"txtvers": "1", "rp": "ipp/print"},
	}
	got := b.resolved()
	if len(got) != 1 || !got[0].equal(want) {
		t.Fatalf("resolved %+v, want %+v", got, want)
	}
	if hostPorts := got[0].HostPorts(); !slices.Equal(hostPorts, []string{"192.168.1.20:631"}) {
		t.Fatalf("host ports = %v", hostPorts)
	}
	if questions := b.nextQuestions(now); len(questions) != 0 {
		t.Fatalf("asked %d questions about a resolved service", len(questions))
	}
}

// TestBrowserAsksForMissingRecords verifies that a bare announcement leads to
// questions for the records it lacks, and resolves once they arrive.
func TestBrowserAsksForMissingRecords(t *testing.T) {
	// Announce the instance alone, which leaves its SRV and TXT unknown.
	b, now := newBrowser(testType), time.Unix(100, 0)
	b.handle(response(t, pointer(testInstance)), now)
	if n := len(b.nextQuestions(now)); n != 2 || len(b.resolved()) != 0 {
		t.Fatalf("asked %d questions with %d resolved, want 2 and 0", n, len(b.resolved()))
	}

	// Add both, which leaves the host's IPv4 and IPv6 addresses.
	b.handle(response(t, location(), attributes()), now)
	if n := len(b.nextQuestions(now)); n != 2 || len(b.resolved()) != 0 {
		t.Fatalf("asked %d questions with %d resolved, want 2 and 0", n, len(b.resolved()))
	}
	b.handle(response(t, address("10.0.0.5")), now)
	if len(b.resolved()) != 1 {
		t.Fatal("the service did not resolve once its address arrived")
	}
}

// TestBrowserForgetsServices verifies that a goodbye withdraws a service and
// that a silent one expires.
func TestBrowserForgetsServices(t *testing.T) {
	// Withdraw a resolved service with a zero TTL.
	b, now := newBrowser(testType), time.Unix(100, 0)
	full := response(t, pointer(testInstance), location(), attributes(), address("10.0.0.5"))
	b.handle(full, now)
	goodbye := pointer(testInstance)
	goodbye.Header.TTL = 0
	b.handle(response(t, goodbye), now)
	if got := b.resolved(); len(got) != 0 {
		t.Fatalf("a withdrawn service is still reported: %+v", got)
	}

	// Keep a service through missed queries, then expire it with its host.
	b.handle(full, now)
	b.nextQuestions(now.Add(expireAfter))
	if len(b.resolved()) != 1 {
		t.Fatal("the service expired early")
	}
	b.nextQuestions(now.Add(expireAfter + time.Second))
	if len(b.instances) != 0 || len(b.hosts) != 0 {
		t.Fatalf("kept %d instances and %d hosts after expiry", len(b.instances), len(b.hosts))
	}
}

// TestBrowserRefusesHostileAnswers verifies that answers cannot name an
// address outside the local network, add unrelated hosts, or grow the table.
func TestBrowserRefusesHostileAnswers(t *testing.T) {
	// Offer loopback and public addresses for a tracked host.
	b, now := newBrowser(testType), time.Unix(100, 0)
	b.handle(response(t, location(), attributes(), address("127.0.0.1"), address("8.8.8.8")), now)
	if len(b.hosts) != 0 {
		t.Fatalf("accepted addresses %v", slices.Collect(maps.Values(b.hosts))[0].addrs)
	}

	// Send addresses of hosts and instances of services nobody asked about.
	b.handle(response(t,
		record("other.local.", &dnsmessage.AResource{A: [4]byte{10, 0, 0, 9}}),
		record("x._ssh._tcp.local.", &dnsmessage.TXTResource{TXT: []string{"a=b"}}),
	), now)
	if len(b.hosts) != 0 || len(b.instances) != 1 {
		t.Fatalf("tracked %d hosts and %d instances, want 0 and 1", len(b.hosts), len(b.instances))
	}

	// Announce more instances than the table holds.
	for i := range 2 * maxInstances {
		b.handle(response(t, pointer("p"+strconv.Itoa(i)+"._ipp._tcp.local.")), now)
	}
	if len(b.instances) != maxInstances {
		t.Fatalf("tracked %d instances, want %d", len(b.instances), maxInstances)
	}
}
