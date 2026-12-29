package lan

// Stateless DNS-SD browsing for the spacewave service, replacing pion's
// conn.Browse. pion/mdns/v2 keeps per-session seen and pending maps keyed by
// instance name that nothing prunes while the session lives, so any host on
// the LAN could grow them by sending responses with many instance names. This
// browser keeps no per-instance state: each response packet is parsed in one
// pass, and each TXT record naming a spacewave instance goes straight to the
// beacon matcher or is dropped. Hostile traffic costs only the per-packet
// parse, bounded by the read buffer.
//
// Queries carry the QU bit and leave from an ephemeral port, so responders
// answer by unicast to this browser alone (RFC 6762 sections 5.4 and 6.7).
// pion's responder puts the TXT record in the same packet as the PTR answer.

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// browseMinEvery is the initial browse interval and the interval used after
// an interface change or unlinked peer activity. browseMaxEvery caps steady-state
// probing so an idle browser does not wake every second.
//
// //gostyle:timer external
const (
	browseMinEvery = time.Second
	browseMaxEvery = 15 * time.Second
)

// ifaceRefreshEvery is how often the browser refreshes net.Interfaces().
const ifaceRefreshEvery = 20 * time.Second

// browseReadBuf bounds one mDNS response packet, as pion's own reader does.
const browseReadBuf = 9000

// serviceSuffix is the owner name suffix of every spacewave instance record.
var serviceSuffix = []byte("." + ServiceType + "." + ServiceDomain + ".")

// mdnsGroup4 and mdnsGroup6 are the mDNS multicast groups queries go to.
var (
	mdnsGroup4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	mdnsGroup6 = &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: 5353}
)

// browseQuestion packs one QU PTR question for the spacewave service.
func browseQuestion() ([]byte, error) {
	name, err := dnsmessage.NewName(ServiceType + "." + ServiceDomain + ".")
	if err != nil {
		return nil, err
	}
	msg := dnsmessage.Message{
		Questions: []dnsmessage.Question{{
			Name: name,
			Type: dnsmessage.TypePTR,
			// The top bit of the class asks for a unicast response.
			Class: dnsmessage.ClassINET | 0x8000,
		}},
	}
	return msg.Pack()
}

// browse asks for the spacewave service on every multicast interface of
// both address families and feeds each response's beacons to the matcher.
// It returns nil on cancellation, and an error only when neither family can
// bind a socket.
func (c *Controller) browse(ctx context.Context) error {
	// Pack the question every query reuses.
	q, err := browseQuestion()
	if err != nil {
		return errors.Wrap(err, "pack discovery query")
	}

	// Bind one ephemeral socket per address family. A host without IPv6
	// browses on IPv4 alone.
	conn4, err4 := net.ListenPacket("udp4", "0.0.0.0:0")
	conn6, err6 := net.ListenPacket("udp6", "[::]:0")
	if err4 != nil && err6 != nil {
		return errors.Wrap(err4, "bind discovery browse socket")
	}
	var p4 *ipv4.PacketConn
	var p6 *ipv6.PacketConn
	if err4 == nil {
		p4 = ipv4.NewPacketConn(conn4)
	}
	if err6 == nil {
		p6 = ipv6.NewPacketConn(conn6)
	}

	// Read each socket on its own goroutine until ctx ends, then close the
	// sockets to release the readers and join them.
	readers := 0
	readDone := make(chan struct{}, 2)
	for _, conn := range []net.PacketConn{conn4, conn6} {
		if conn == nil {
			continue
		}
		readers++
		go func() {
			defer func() { readDone <- struct{}{} }()
			c.readBrowseResponses(conn)
		}()
	}
	defer func() {
		if conn4 != nil {
			_ = conn4.Close()
		}
		if conn6 != nil {
			_ = conn6.Close()
		}
		for range readers {
			<-readDone
		}
	}()

	// Prepare the browse query backoff state and timer.
	// Responders are an external system with no event to watch.
	cache := &ifaceCache{listFn: net.Interfaces}
	delay := browseMinEvery
	timer := time.NewTimer(delay) //gostyle:timer external
	defer timer.Stop()
	first := true
	for {
		ifaces, changed := cache.get(time.Now())
		sendBrowseQueries(p4, p6, q, ifaces)
		reset := changed || c.browseReset.Swap(false)
		if first {
			// Keep the second probe at browseMinEvery for fast startup discovery.
			delay = browseMinEvery
			first = false
		} else {
			delay = nextBrowseDelay(delay, reset)
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
}

// ifaceCache caches net.Interfaces() for ifaceRefreshEvery and reports when
// the observed interface list changed.
type ifaceCache struct {
	listFn     func() ([]net.Interface, error)
	ifaces     []net.Interface
	refreshed  time.Time
	hasRefresh bool
}

// get returns the cached interfaces, refreshing when unset or older than
// ifaceRefreshEvery. It reports whether the refreshed list differs from the
// previous snapshot.
func (c *ifaceCache) get(now time.Time) ([]net.Interface, bool) {
	// Return the cached interface snapshot until ifaceRefreshEvery elapses.
	if c.hasRefresh && now.Sub(c.refreshed) < ifaceRefreshEvery {
		return c.ifaces, false
	}

	// Refresh from the OS and report whether the snapshot changed.
	next, err := c.listFn()
	if err != nil {
		if c.hasRefresh {
			c.refreshed = now
		}
		return c.ifaces, false
	}
	changed := !c.hasRefresh || ifacesChanged(c.ifaces, next)
	c.ifaces = next
	c.refreshed = now
	c.hasRefresh = true
	return c.ifaces, changed
}

// ifacesChanged reports whether two net.Interface snapshots differ in identity,
// flags, MTU, or hardware address.
func ifacesChanged(a, b []net.Interface) bool {
	if len(a) != len(b) {
		return true
	}
	for i := range a {
		if a[i].Index != b[i].Index ||
			a[i].Name != b[i].Name ||
			a[i].Flags != b[i].Flags ||
			a[i].MTU != b[i].MTU ||
			!slices.Equal(a[i].HardwareAddr, b[i].HardwareAddr) {
			return true
		}
	}
	return false
}

// nextBrowseDelay returns the next browse interval, doubling up to
// browseMaxEvery unless reset restores browseMinEvery.
func nextBrowseDelay(cur time.Duration, reset bool) time.Duration {
	if reset || cur < browseMinEvery {
		return browseMinEvery
	}
	return min(cur*2, browseMaxEvery)
}

// sendBrowseQueries multicasts q out of every up, multicast-capable
// interface. A send failure on one interface, such as one with no address of
// that family, skips that interface until the next query.
func sendBrowseQueries(p4 *ipv4.PacketConn, p6 *ipv6.PacketConn, q []byte, ifaces []net.Interface) {
	// Send one question per interface and family.
	for i := range ifaces {
		ifi := &ifaces[i]
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		if p4 != nil && p4.SetMulticastInterface(ifi) == nil {
			_, _ = p4.WriteTo(q, nil, mdnsGroup4)
		}
		if p6 != nil && p6.SetMulticastInterface(ifi) == nil {
			_, _ = p6.WriteTo(q, nil, mdnsGroup6)
		}
	}
}

// readBrowseResponses reads response packets from conn until it closes.
func (c *Controller) readBrowseResponses(conn net.PacketConn) {
	buf := make([]byte, browseReadBuf)
	for {
		n, from, err := conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		udp, ok := from.(*net.UDPAddr)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(udp.IP)
		if !ok {
			continue
		}
		c.handleBrowseResponse(buf[:n], addr.Unmap().WithZone(udp.Zone))
	}
}

// handleBrowseResponse parses one mDNS packet in a single pass and routes
// each TXT record that names a spacewave instance to the beacon matcher.
// Records of other types and services are skipped without decoding. The
// instance label is the token; the token and the AEAD hint authenticate the
// beacon, so a TXT record needs no accompanying PTR or SRV.
func (c *Controller) handleBrowseResponse(raw []byte, from netip.Addr) {
	// Refuse anything but a response.
	var p dnsmessage.Parser
	hdr, err := p.Start(raw)
	if err != nil || !hdr.Response {
		return
	}
	if err := p.SkipAllQuestions(); err != nil {
		return
	}

	// Walk the answer, authority, and additional sections in order.
	for section := range 3 {
		for {
			var h dnsmessage.ResourceHeader
			switch section {
			case 0:
				h, err = p.AnswerHeader()
			case 1:
				h, err = p.AuthorityHeader()
			default:
				h, err = p.AdditionalHeader()
			}
			if errors.Is(err, dnsmessage.ErrSectionDone) {
				break
			}
			if err != nil {
				return
			}
			label, ok := instanceLabel(h)
			if !ok {
				if err := skipResource(&p, section); err != nil {
					return
				}
				continue
			}
			txt, err := p.TXTResource()
			if err != nil {
				return
			}
			if hint := txtLookup(txt.TXT, txtHintKey); hint != "" {
				c.matchBeacon(from, label, hint)
			}
		}
	}
}

// instanceLabel returns the instance label of a TXT record owned by a
// spacewave instance name, matching the service suffix case-insensitively.
func instanceLabel(h dnsmessage.ResourceHeader) (string, bool) {
	// Only TXT records carry the hint.
	if h.Type != dnsmessage.TypeTXT {
		return "", false
	}

	// Keep a name with a non-empty label before the service suffix.
	name := h.Name.Data[:h.Name.Length]
	if len(name) <= len(serviceSuffix) {
		return "", false
	}
	cut := len(name) - len(serviceSuffix)
	if !bytes.EqualFold(name[cut:], serviceSuffix) {
		return "", false
	}
	return string(name[:cut]), true
}

// skipResource skips the current resource body of the given section.
func skipResource(p *dnsmessage.Parser, section int) error {
	switch section {
	case 0:
		return p.SkipAnswer()
	case 1:
		return p.SkipAuthority()
	default:
		return p.SkipAdditional()
	}
}

// txtLookup returns the value of the first TXT string with key.
func txtLookup(txt []string, key string) string {
	for _, entry := range txt {
		if len(entry) > len(key) && entry[len(key)] == '=' && entry[:len(key)] == key {
			return entry[len(key)+1:]
		}
	}
	return ""
}
