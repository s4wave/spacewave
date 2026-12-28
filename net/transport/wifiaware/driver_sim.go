package wifiaware

import (
	"encoding/binary"
	"net"
	"slices"
	"strconv"
	"sync"

	"github.com/pkg/errors"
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
