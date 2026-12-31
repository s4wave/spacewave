// Package dnssd browses DNS-SD services on the local network over mDNS.
//
// Querier multicasts questions and hands each response packet to its caller.
// Browse builds on it to report the resolved services of one type.
//
// Queries carry the QU bit and leave from an ephemeral port, so responders
// answer by unicast to this process alone (RFC 6762 sections 5.4 and 6.7).
package dnssd

import (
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

// Domain is the DNS-SD domain of the local network.
const Domain = "local"

// queryMinEvery is the initial query interval and the interval used after an
// interface change or a reset. queryMaxEvery caps steady-state probing so an
// idle browser does not wake every second.
//
// //gostyle:timer external
const (
	queryMinEvery = time.Second
	queryMaxEvery = 15 * time.Second
)

// ifaceRefreshEvery is how often the querier refreshes net.Interfaces().
const ifaceRefreshEvery = 20 * time.Second

// readBufSize bounds one mDNS response packet.
const readBufSize = 9000

// mdnsGroup4 and mdnsGroup6 are the mDNS multicast groups queries go to.
var (
	mdnsGroup4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	mdnsGroup6 = &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: 5353}
)

// Querier repeats questions on every multicast interface and delivers the
// responses.
type Querier struct {
	// Questions returns the packed queries of the next round.
	Questions func() [][]byte
	// Reset reports, once per round, whether to restore the shortest interval.
	// Nil never resets.
	Reset func() bool
	// Handle receives each packet and the address that sent it. Both address
	// families call it concurrently, and it must not retain the packet.
	Handle func(packet []byte, from netip.Addr)
}

// PackQuestion packs one query for the records of type typ at name, asking for
// a unicast response.
func PackQuestion(name string, typ dnsmessage.Type) ([]byte, error) {
	qname, err := dnsmessage.NewName(name)
	if err != nil {
		return nil, err
	}
	msg := dnsmessage.Message{
		Questions: []dnsmessage.Question{{
			Name: qname,
			Type: typ,
			// The top bit of the class asks for a unicast response.
			Class: dnsmessage.ClassINET | 0x8000,
		}},
	}
	return msg.Pack()
}

// Run queries on both address families until ctx ends. It returns nil on
// cancellation, and an error only when neither family can bind a socket.
func (q *Querier) Run(ctx context.Context) error {
	// Bind one ephemeral socket per address family. A host without IPv6
	// browses on IPv4 alone.
	conn4, err4 := net.ListenPacket("udp4", "0.0.0.0:0")
	conn6, err6 := net.ListenPacket("udp6", "[::]:0")
	if err4 != nil && err6 != nil {
		return errors.Wrap(err4, "bind mdns query socket")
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
			q.readResponses(conn)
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

	// Prepare the query backoff state and timer.
	// Responders are an external system with no event to watch.
	cache := &ifaceCache{listFn: net.Interfaces}
	delay := queryMinEvery
	timer := time.NewTimer(delay) //gostyle:timer external
	defer timer.Stop()
	first := true
	for {
		ifaces, changed := cache.get(time.Now())
		for _, question := range q.Questions() {
			sendQuery(p4, p6, question, ifaces)
		}
		reset := q.Reset != nil && q.Reset() || changed
		if first {
			// Keep the second probe at queryMinEvery for fast startup discovery.
			delay = queryMinEvery
			first = false
		} else {
			delay = nextQueryDelay(delay, reset)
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

// nextQueryDelay returns the next query interval, doubling up to
// queryMaxEvery unless reset restores queryMinEvery.
func nextQueryDelay(cur time.Duration, reset bool) time.Duration {
	if reset || cur < queryMinEvery {
		return queryMinEvery
	}
	return min(cur*2, queryMaxEvery)
}

// sendQuery multicasts question out of every up, multicast-capable
// interface. A send failure on one interface, such as one with no address of
// that family, skips that interface until the next query.
func sendQuery(p4 *ipv4.PacketConn, p6 *ipv6.PacketConn, question []byte, ifaces []net.Interface) {
	// Send one question per interface and family.
	for i := range ifaces {
		ifi := &ifaces[i]
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		if p4 != nil && p4.SetMulticastInterface(ifi) == nil {
			_, _ = p4.WriteTo(question, nil, mdnsGroup4)
		}
		if p6 != nil && p6.SetMulticastInterface(ifi) == nil {
			_, _ = p6.WriteTo(question, nil, mdnsGroup6)
		}
	}
}

// readResponses reads response packets from conn until it closes.
func (q *Querier) readResponses(conn net.PacketConn) {
	buf := make([]byte, readBufSize)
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
		q.Handle(buf[:n], addr.Unmap().WithZone(udp.Zone))
	}
}
