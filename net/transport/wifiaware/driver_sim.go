package wifiaware

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/util/deadline"
)

// ErrPeerOutOfRange is returned by SimDriver.OpenDataPath when the target peer
// is currently out of simulated Wi-Fi Aware radio range.
var ErrPeerOutOfRange = errors.New("simulated wifiaware peer is out of range")

// simPair identifies an unordered pair of simulated peers by their handles.
type simPair struct {
	a string
	b string
}

// makeSimPair canonicalizes a peer pair so (a, b) and (b, a) map identically.
func makeSimPair(a, b string) simPair {
	if a > b {
		return simPair{a: b, b: a}
	}
	return simPair{a: a, b: b}
}

// simPub is one active NAN publication registered on a SimDriver.
type simPub struct {
	id   uint64
	spec ServiceSpec
}

// simSub is one active NAN subscription registered on a SimDriver.
type simSub struct {
	id          uint64
	serviceName string
	onMatch     func(DiscoveredPeer)
}

// SimRadio is an in-memory multi-peer Wi-Fi Aware radio medium with range and
// packet-drop controls for deterministic testing of NearbyLink transitions.
type SimRadio struct {
	mtx        sync.RWMutex
	nextID     uint32
	drivers    map[string]*SimDriver
	byIP       map[string]*SimDriver
	outOfRange map[simPair]bool
	packetDrop map[simPair]bool
}

// NewSimRadio constructs a new in-memory simulated Wi-Fi Aware radio medium.
func NewSimRadio() *SimRadio {
	return &SimRadio{
		drivers:    make(map[string]*SimDriver),
		byIP:       make(map[string]*SimDriver),
		outOfRange: make(map[simPair]bool),
		packetDrop: make(map[simPair]bool),
	}
}

// NewDriver registers a new simulated Wi-Fi Aware peer on the radio medium
// with a unique IPv6 link-local address.
func (r *SimRadio) NewDriver(name string) *SimDriver {
	// Allocate a unique peer handle under the radio lock.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.nextID++
	id := r.nextID
	handle := name
	if handle == "" {
		handle = "sim-" + strconv.FormatUint(uint64(id), 10)
	}

	// Derive a unique IPv6 link-local address (fe80::200:ff:fe00:<id>).
	ip := make(net.IP, net.IPv6len)
	ip[0] = 0xfe
	ip[1] = 0x80
	ip[8] = 0x02
	ip[11] = 0xff
	binary.BigEndian.PutUint32(ip[12:16], 0xfe000000|(id&0x00ffffff))

	// Construct and index the simulated driver.
	drv := &SimDriver{
		radio:    r,
		handle:   handle,
		ip:       ip,
		nextPort: 40000,
		conns:    make(map[int]*simPacketConn),
		pubs:     make(map[uint64]simPub),
		subs:     make(map[uint64]simSub),
	}
	r.drivers[handle] = drv
	r.byIP[ip.String()] = drv
	return drv
}

// SetInRange controls whether peers a and b are within simulated NAN radio
// range. Moving peers back into range triggers immediate discovery delivery
// for any matching active publications and subscriptions.
func (r *SimRadio) SetInRange(a, b *SimDriver, inRange bool) {
	// Update the range matrix under the radio lock.
	pair := makeSimPair(a.handle, b.handle)
	r.mtx.Lock()
	wasOut := r.outOfRange[pair]
	if inRange {
		delete(r.outOfRange, pair)
	} else {
		r.outOfRange[pair] = true
	}
	r.mtx.Unlock()

	// Deliver active publications across the pair when they re-enter range.
	if inRange && wasOut {
		r.deliverPairDiscovery(a, b)
		r.deliverPairDiscovery(b, a)
	}
}

// SetPacketDrop toggles simulated RF packet loss between peers a and b without
// altering discovery range.
func (r *SimRadio) SetPacketDrop(a, b *SimDriver, drop bool) {
	pair := makeSimPair(a.handle, b.handle)
	r.mtx.Lock()
	if drop {
		r.packetDrop[pair] = true
	} else {
		delete(r.packetDrop, pair)
	}
	r.mtx.Unlock()
}

// isInRange reports whether two handles are currently within radio range.
func (r *SimRadio) isInRange(a, b string) bool {
	if a == b {
		return true
	}
	r.mtx.RLock()
	defer r.mtx.RUnlock()
	return !r.outOfRange[makeSimPair(a, b)]
}

// isDroppingPackets reports whether RF packets between a and b should be dropped.
func (r *SimRadio) isDroppingPackets(a, b string) bool {
	// Self-addressed packets are never dropped.
	if a == b {
		return false
	}

	// Check whether the pair is out of range or explicitly dropping packets.
	r.mtx.RLock()
	defer r.mtx.RUnlock()
	pair := makeSimPair(a, b)
	return r.outOfRange[pair] || r.packetDrop[pair]
}

// deliverPairDiscovery delivers all active publications on publisher to
// matching subscriptions on subscriber.
func (r *SimRadio) deliverPairDiscovery(publisher, subscriber *SimDriver) {
	// Snapshot publications and subscriptions without holding both locks at once.
	pubs := publisher.snapshotPubs()
	subs := subscriber.snapshotSubs()
	for _, p := range pubs {
		for _, s := range subs {
			if s.serviceName == p.spec.ServiceName {
				dp := DiscoveredPeer{
					ServiceName: p.spec.ServiceName,
					PeerHandle:  publisher.handle,
					ServiceInfo: slices.Clone(p.spec.ServiceInfo),
				}
				go s.onMatch(dp)
			}
		}
	}
}

// notifyNewPub delivers a newly published service to all in-range subscribers.
func (r *SimRadio) notifyNewPub(publisher *SimDriver, spec ServiceSpec) {
	// Snapshot all other drivers currently registered on the radio.
	r.mtx.RLock()
	targets := make([]*SimDriver, 0, len(r.drivers))
	for _, d := range r.drivers {
		if d != publisher && !r.outOfRange[makeSimPair(publisher.handle, d.handle)] {
			targets = append(targets, d)
		}
	}
	r.mtx.RUnlock()

	// Deliver to matching subscriptions on every in-range peer.
	for _, subDrv := range targets {
		for _, s := range subDrv.snapshotSubs() {
			if s.serviceName == spec.ServiceName {
				dp := DiscoveredPeer{
					ServiceName: spec.ServiceName,
					PeerHandle:  publisher.handle,
					ServiceInfo: slices.Clone(spec.ServiceInfo),
				}
				go s.onMatch(dp)
			}
		}
	}
}

// notifyNewSub delivers all existing in-range publications matching sub.
func (r *SimRadio) notifyNewSub(subscriber *SimDriver, sub simSub) {
	// Snapshot all in-range publishers.
	r.mtx.RLock()
	publishers := make([]*SimDriver, 0, len(r.drivers))
	for _, d := range r.drivers {
		if d != subscriber && !r.outOfRange[makeSimPair(subscriber.handle, d.handle)] {
			publishers = append(publishers, d)
		}
	}
	r.mtx.RUnlock()

	// Deliver matching active publications to the new subscription.
	for _, pubDrv := range publishers {
		for _, p := range pubDrv.snapshotPubs() {
			if p.spec.ServiceName == sub.serviceName {
				dp := DiscoveredPeer{
					ServiceName: p.spec.ServiceName,
					PeerHandle:  pubDrv.handle,
					ServiceInfo: slices.Clone(p.spec.ServiceInfo),
				}
				go sub.onMatch(dp)
			}
		}
	}
}

// routePacket delivers a UDP datagram from src to dstAddr on the simulated medium.
func (r *SimRadio) routePacket(src *SimDriver, fromAddr net.Addr, payload []byte, dstAddr net.Addr) (int, error) {
	// Extract destination IP and port.
	ua, ok := dstAddr.(*net.UDPAddr)
	if !ok {
		return 0, &net.AddrError{Err: "expected *net.UDPAddr", Addr: dstAddr.String()}
	}

	// Look up the destination driver and check range / drop state.
	r.mtx.RLock()
	dst := r.byIP[ua.IP.String()]
	r.mtx.RUnlock()
	if dst == nil {
		return len(payload), nil
	}
	if r.isDroppingPackets(src.handle, dst.handle) {
		return len(payload), nil
	}

	// Enqueue a copy of the payload into the destination PacketConn if open.
	dst.mtx.RLock()
	conn := dst.conns[ua.Port]
	dst.mtx.RUnlock()
	if conn != nil {
		conn.enqueue(payload, fromAddr)
	}
	return len(payload), nil
}

// SimDriver is one simulated peer's Wi-Fi Aware Driver attached to a SimRadio.
type SimDriver struct {
	radio  *SimRadio
	handle string
	ip     net.IP

	mtx      sync.RWMutex
	closed   bool
	nextPort int
	nextSeq  uint64
	conns    map[int]*simPacketConn
	pubs     map[uint64]simPub
	subs     map[uint64]simSub
}

// PeerHandle returns this simulated peer's NAN handle.
func (d *SimDriver) PeerHandle() string {
	return d.handle
}

// LocalIP returns this simulated peer's IPv6 link-local address.
func (d *SimDriver) LocalIP() net.IP {
	return slices.Clone(d.ip)
}

// ActivePublications returns the number of currently active publications for
// serviceName on this driver.
func (d *SimDriver) ActivePublications(serviceName string) int {
	// Count active publications matching serviceName under the read lock.
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	count := 0
	for _, p := range d.pubs {
		if p.spec.ServiceName == serviceName {
			count++
		}
	}
	return count
}

// Available reports nil while the simulated driver is open.
func (d *SimDriver) Available(context.Context) error {
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	if d.closed {
		return ErrUnsupported
	}
	return nil
}

// Start binds a fresh ephemeral IPv6 link-local PacketConn on the simulated
// NAN interface.
func (d *SimDriver) Start(context.Context) (net.PacketConn, error) {
	// Allocate a unique ephemeral port under the driver lock.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if d.closed {
		return nil, net.ErrClosed
	}
	d.nextPort++
	port := d.nextPort

	// Build and index the simulated IPv6 link-local PacketConn.
	localAddr := &net.UDPAddr{
		IP:   slices.Clone(d.ip),
		Port: port,
		Zone: "nan0",
	}
	conn := newSimPacketConn(d, localAddr, func() {
		d.mtx.Lock()
		delete(d.conns, port)
		d.mtx.Unlock()
	})
	d.conns[port] = conn
	return conn, nil
}

// Publish advertises spec on the simulated radio until the returned cancel
// function is called or the driver closes.
func (d *SimDriver) Publish(_ context.Context, spec ServiceSpec) (func(), error) {
	// Record the publication under the driver lock.
	d.mtx.Lock()
	if d.closed {
		d.mtx.Unlock()
		return nil, net.ErrClosed
	}
	d.nextSeq++
	id := d.nextSeq
	cloned := ServiceSpec{
		ServiceName: spec.ServiceName,
		ServiceInfo: slices.Clone(spec.ServiceInfo),
		MatchFilter: slices.Clone(spec.MatchFilter),
	}
	d.pubs[id] = simPub{id: id, spec: cloned}
	d.mtx.Unlock()

	// Notify in-range subscribers immediately.
	d.radio.notifyNewPub(d, cloned)
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mtx.Lock()
			delete(d.pubs, id)
			d.mtx.Unlock()
		})
	}, nil
}

// Subscribe listens for serviceName on the simulated radio until the returned
// cancel function is called or the driver closes.
func (d *SimDriver) Subscribe(_ context.Context, serviceName string, onMatch func(DiscoveredPeer)) (func(), error) {
	// Record the subscription under the driver lock.
	d.mtx.Lock()
	if d.closed {
		d.mtx.Unlock()
		return nil, net.ErrClosed
	}
	d.nextSeq++
	id := d.nextSeq
	sub := simSub{id: id, serviceName: serviceName, onMatch: onMatch}
	d.subs[id] = sub
	d.mtx.Unlock()

	// Deliver any already-active in-range publications immediately.
	d.radio.notifyNewSub(d, sub)
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mtx.Lock()
			delete(d.subs, id)
			d.mtx.Unlock()
		})
	}, nil
}

// OpenDataPath returns the remote simulated peer's IPv6 link-local address
// when the peers are in range, or ErrPeerOutOfRange otherwise.
func (d *SimDriver) OpenDataPath(_ context.Context, peerHandle string) (net.Addr, error) {
	// Verify range and look up the remote peer's IPv6 link-local address.
	if !d.radio.isInRange(d.handle, peerHandle) {
		return nil, ErrPeerOutOfRange
	}
	d.radio.mtx.RLock()
	remote := d.radio.drivers[peerHandle]
	d.radio.mtx.RUnlock()
	if remote == nil {
		return nil, errors.Errorf("unknown simulated wifiaware peer %q", peerHandle)
	}
	return &net.UDPAddr{
		IP:   slices.Clone(remote.ip),
		Port: 0,
		Zone: "nan0",
	}, nil
}

// ResolveAddr parses a simulated IPv6 link-local UDP address string.
func (d *SimDriver) ResolveAddr(addr string) (net.Addr, error) {
	return net.ResolveUDPAddr("udp6", addr)
}

// Close tears down all publications, subscriptions, and packet connections on
// this simulated driver.
func (d *SimDriver) Close() error {
	// Mark closed and detach all state under the lock.
	d.mtx.Lock()
	d.closed = true
	conns := make([]*simPacketConn, 0, len(d.conns))
	for _, c := range d.conns {
		conns = append(conns, c)
	}
	clear(d.conns)
	clear(d.pubs)
	clear(d.subs)
	d.mtx.Unlock()

	// Close every bound PacketConn outside the lock.
	for _, c := range conns {
		_ = c.Close()
	}
	return nil
}

// snapshotPubs returns a copy of all active publications on d.
func (d *SimDriver) snapshotPubs() []simPub {
	// Copy active publications under the read lock.
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	out := make([]simPub, 0, len(d.pubs))
	for _, p := range d.pubs {
		out = append(out, p)
	}
	return out
}

// snapshotSubs returns a copy of all active subscriptions on d.
func (d *SimDriver) snapshotSubs() []simSub {
	// Copy active subscriptions under the read lock.
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	out := make([]simSub, 0, len(d.subs))
	for _, s := range d.subs {
		out = append(out, s)
	}
	return out
}

// simPacket is one queued datagram in a simPacketConn.
type simPacket struct {
	data []byte
	addr net.Addr
}

// simPacketConn implements net.PacketConn over SimRadio with deadline support.
type simPacketConn struct {
	driver    *SimDriver
	localAddr net.Addr
	onClose   func()

	ctx       context.Context
	ctxCancel context.CancelFunc
	rd        *deadline.Deadline
	wd        *deadline.Deadline
	packetCh  chan simPacket
	closed    atomic.Bool
	closeOnce sync.Once
}

// newSimPacketConn constructs an in-memory net.PacketConn attached to driver.
func newSimPacketConn(driver *SimDriver, localAddr net.Addr, onClose func()) *simPacketConn {
	ctx, cancel := context.WithCancel(context.Background())
	return &simPacketConn{
		driver:    driver,
		localAddr: localAddr,
		onClose:   onClose,
		ctx:       ctx,
		ctxCancel: cancel,
		rd:        deadline.New(ctx),
		wd:        deadline.New(ctx),
		packetCh:  make(chan simPacket, 256),
	}
}

// enqueue delivers a copy of data from addr into the conn's receive queue.
func (c *simPacketConn) enqueue(data []byte, addr net.Addr) {
	if c.closed.Load() {
		return
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	select {
	case c.packetCh <- simPacket{data: cp, addr: addr}:
	default:
	}
}

// ReadFrom reads the next simulated datagram, honoring read deadlines and Close.
func (c *simPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	// Wait for either an incoming packet or deadline/close cancellation.
	ctx := c.rd.Context()
	if ctx.Err() != nil {
		return 0, nil, simContextErr(ctx)
	}
	var pkt simPacket
	select {
	case <-ctx.Done():
		return 0, nil, simContextErr(ctx)
	case pkt = <-c.packetCh:
	}

	// Copy the datagram into p and report truncation if p is too small.
	n := copy(p, pkt.data)
	if n < len(pkt.data) {
		return n, pkt.addr, io.ErrShortBuffer
	}
	return n, pkt.addr, nil
}

// WriteTo sends p to addr across SimRadio.
func (c *simPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	ctx := c.wd.Context()
	if ctx.Err() != nil {
		return 0, simContextErr(ctx)
	}
	return c.driver.radio.routePacket(c.driver, c.localAddr, p, addr)
}

// Close closes the simulated PacketConn and unblocks any pending reads.
func (c *simPacketConn) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		c.ctxCancel()
		if c.onClose != nil {
			c.onClose()
		}
	})
	return nil
}

// LocalAddr returns the simulated IPv6 link-local UDP address.
func (c *simPacketConn) LocalAddr() net.Addr {
	return c.localAddr
}

// SetDeadline sets both read and write deadlines.
func (c *simPacketConn) SetDeadline(t time.Time) error {
	c.rd.Set(t)
	c.wd.Set(t)
	return nil
}

// SetReadDeadline sets the read deadline.
func (c *simPacketConn) SetReadDeadline(t time.Time) error {
	c.rd.Set(t)
	return nil
}

// SetWriteDeadline sets the write deadline.
func (c *simPacketConn) SetWriteDeadline(t time.Time) error {
	c.wd.Set(t)
	return nil
}

// simContextErr converts a canceled deadline context into os.ErrDeadlineExceeded
// or net.ErrClosed as expected by quic-go.
func simContextErr(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return os.ErrDeadlineExceeded
	}
	return net.ErrClosed
}

var (
	// _ is a type assertion.
	_ Driver = (*SimDriver)(nil)
	// _ is a type assertion.
	_ net.PacketConn = (*simPacketConn)(nil)
)
