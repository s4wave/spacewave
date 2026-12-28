package wifiaware

import (
	"context"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/util/deadline"
)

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
