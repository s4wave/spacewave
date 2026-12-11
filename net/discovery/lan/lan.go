// Package lan discovers enrolled peers on a shared local network and dials
// them over one long-lived UDP transport, without broadcasting any cleartext
// identity.
//
// Each peer advertises one DNS-SD service instance whose TXT record carries
// one entry per live rendezvous scope: the rotating token, an AEAD-sealed
// peer ID hint, and the UDP listen port the sender dials back on. A matching
// peer opens the hint, skips peers it already reaches at an equal or better
// link path, breaks simultaneous dials by peer ID order, and dials through
// the session's long-lived UDP transport without restarting its listener. A
// bounded per-address cooldown keeps repeated beacons from causing a dial
// storm.
package lan

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/pion/logging"
	"github.com/pion/mdns/v2"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// ServiceType is the DNS-SD service type this package browses and answers.
const ServiceType = "_spacewave._udp"

// ServiceDomain is the DNS-SD domain this package browses on.
const ServiceDomain = "local"

// txtHintKey carries one beacon's sealed peer ID hint as base64.
const txtHintKey = "h"

// txtPortKey carries the advertising peer's UDP listen port.
const txtPortKey = "p"

// dialCooldownDur bounds how often one remote address is dialed after a
// beacon, so repeated announcements never cause a dial storm.
const dialCooldownDur = 30 * time.Second

// cooldownEntries bounds the per-address dial cooldown table.
const cooldownEntries = 64

// dialStagger is how long a dial to one address of a peer runs before a dial
// to another of its addresses may start, as in Happy Eyeballs (RFC 8305).
// Racing every address at once can link the peer twice; the remote sees both
// sessions arrive from one local socket and closes the older one.
const dialStagger = 250 * time.Millisecond

// dialWorkers bounds how many discovered-peer dials run at once, so a burst
// of beacons never opens an unbounded number of handshakes.
const dialWorkers = 4

// dialQueueSize bounds the beacons waiting for a dial worker.
const dialQueueSize = 64

// dialTimeout bounds each discovered-peer handshake so blackholed addresses
// cannot pin dial workers.
const dialTimeout = 10 * time.Second

// announceEvery is how often the TXT record refreshes so new peers on the
// network see the current tokens without waiting for a browse query.
//
// //gostyle:timer external
const announceEvery = time.Minute

// PeerDialer dials one peer's address on the long-lived UDP transport.
type PeerDialer interface {
	// DialPeerAddr dials peerID at address and returns its link.
	DialPeerAddr(ctx context.Context, peerID peer.ID, address string) (link.Link, error)
}

// LinkedPeers reports each peer's best live link path class.
type LinkedPeers interface {
	// PeerPath returns the remote peer's current best path class, and
	// whether any live link to it exists.
	PeerPath(remote peer.ID) (link.Path, bool)
}

// Controller advertises and discovers peers on the local network.
type Controller struct {
	// le logs discovery activity.
	le *logrus.Entry
	// set supplies the rotating token table and sealed hints.
	set *rendezvous.Set
	// localPeer is the session's own peer ID.
	localPeer peer.ID
	// listenPort is the UDP port remote peers dial back on.
	listenPort uint16
	// dialer dials discovered peers over the long-lived UDP transport.
	dialer PeerDialer
	// linked reports each peer's best live path class.
	linked LinkedPeers

	// mtx guards the cooldown table and the dialing set.
	mtx sync.Mutex
	// cooldown records when each address was last dialed, bounded to
	// cooldownEntries entries.
	cooldown map[string]time.Time
	// advertised tracks the live instance labels, guarded by mtx.
	advertised map[string]struct{}
	// dialing maps each peer with a dial in flight to its dial race, guarded
	// by mtx. The entry is removed when the race's last dial ends.
	dialing map[peer.ID]*peerDials
	// dials carries matched beacons to the bounded dial workers.
	dials chan dialRequest
}

// dialRequest is one matched beacon waiting for a dial worker.
type dialRequest struct {
	// remote is the discovered peer.
	remote peer.ID
	// address is the host:port to dial.
	address string
}

// peerDials is the staggered dial race to one peer's addresses. Fields are
// guarded by the controller's mtx.
type peerDials struct {
	// ctx scopes every dial in the race; cancel ends them once one links.
	ctx    context.Context
	cancel context.CancelFunc
	// linked reports a dial in the race linked the peer.
	linked bool
	// active counts the dials in flight.
	active int
	// lastStart is when the newest dial started.
	lastStart time.Time
	// ended closes when a dial ends, then is replaced.
	ended chan struct{}
}

// NewController constructs a LAN discovery controller. set supplies the
// tokens to advertise and match; dialer and linked come from the session's
// long-lived UDP transport; listenPort is the port advertised for dial-back.
func NewController(
	le *logrus.Entry,
	set *rendezvous.Set,
	localPeer peer.ID,
	listenPort uint16,
	dialer PeerDialer,
	linked LinkedPeers,
) *Controller {
	return &Controller{
		le:         le.WithField("discovery", "lan"),
		set:        set,
		localPeer:  localPeer,
		listenPort: listenPort,
		dialer:     dialer,
		linked:     linked,
		cooldown:   make(map[string]time.Time),
		advertised: make(map[string]struct{}),
		dialing:    make(map[peer.ID]*peerDials),
		dials:      make(chan dialRequest, dialQueueSize),
	}
}

// Execute advertises the current tokens, browses for peers, and dials each
// matching peer until ctx ends. It returns nil on cancellation.
func (c *Controller) Execute(ctx context.Context) error {
	// Bind the IPv4 multicast listener the mDNS server answers on.
	addr4, err := net.ResolveUDPAddr("udp4", mdns.DefaultAddressIPv4)
	if err != nil {
		return err
	}
	l4, err := net.ListenUDP("udp4", addr4)
	if err != nil {
		return errors.Wrap(err, "listen mdns ipv4")
	}
	defer l4.Close()

	// Bind the IPv6 multicast listener beside it.
	addr6, err := net.ResolveUDPAddr("udp6", mdns.DefaultAddressIPv6)
	if err != nil {
		return err
	}
	l6, err := net.ListenUDP("udp6", addr6)
	if err != nil {
		return errors.Wrap(err, "listen mdns ipv6")
	}
	defer l6.Close()

	// Build one mDNS server for answering and browsing, with a logger that
	// surfaces its decisions when the session logs debug.
	conn, err := mdns.NewServer(
		ipv4.NewPacketConn(l4),
		ipv6.NewPacketConn(l6),
		mdns.WithLoggerFactory(newMdnsLoggerFactory(c.le)),
	)
	if err != nil {
		return errors.Wrap(err, "start mdns server")
	}
	defer conn.Close()

	// Subscribe to rendezvous table updates before reading the initial beacons
	// so a Space mount, unmount, or key-epoch rotation during startup is never missed.
	setChanged := c.set.WaitChange()
	beacons := c.set.Advertise(encodeHintPayload(c.localPeer, c.listenPort), time.Now())
	instances := c.serviceInstances(beacons)
	for i := range instances {
		if err := conn.Register(instances[i]); err != nil {
			return errors.Wrap(err, "register mdns service")
		}
	}
	c.rememberAdvertised(beacons)

	// Run the bounded dial workers that own each handshake and join them on exit.
	workerCtx, cancelWorkers := context.WithCancel(ctx)
	workerDone := make(chan struct{}, dialWorkers)
	defer func() {
		cancelWorkers()
		for range dialWorkers {
			<-workerDone
		}
	}()
	for range dialWorkers {
		go func() {
			defer func() { workerDone <- struct{}{} }()
			_ = c.dialPeerLoop(workerCtx)
		}()
	}

	// Route each discovered peer through the beacon handler.
	conn.OnServiceDiscovered(func(evt mdns.ServiceEvent) {
		c.handleBeacon(ctx, evt)
	})

	// Browse for peers until ctx ends. pion/mdns/v2 Browse starts its
	// background query loop and returns immediately on success; restarting it
	// on each announcement tick bounds pion's per-browse deduplication maps.
	browseCtx, cancelBrowse := context.WithCancel(ctx)
	defer func() { cancelBrowse() }()
	if err := conn.Browse(browseCtx, ServiceType); err != nil {
		return errors.Wrap(err, "browse mdns services")
	}

	// The announcement refresh is a radio-side timer: the mDNS peers have
	// no revision to watch, so a periodic re-announce advances epochs,
	// recycles the browse session, and keeps fresh tokens visible.
	//gostyle:timer external
	ticker := time.NewTicker(announceEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cancelBrowse()
			return nil
		case <-setChanged:
			// Re-arm the watch before reading the new snapshot so concurrent
			// Space mounts, unmounts, or key rotations trigger another pass.
			setChanged = c.set.WaitChange()
			c.rotateInstances(conn)
		case <-ticker.C:
			// Advance the token epoch window, rotate mDNS labels, and recycle
			// the browse session so pion's seen/pending tables stay bounded.
			c.set.Refresh(time.Now())
			setChanged = c.set.WaitChange()
			c.rotateInstances(conn)
			cancelBrowse()
			nextCtx, nextCancel := context.WithCancel(ctx)
			cancelBrowse = nextCancel
			if err := conn.Browse(nextCtx, ServiceType); err != nil && ctx.Err() == nil {
				c.le.WithError(err).Warn("failed to restart mdns browse")
			}
		}
	}
}

// serviceInstances builds one service instance per beacon, labeled by the
// beacon's token and carrying the sealed hint and listen port.
func (c *Controller) serviceInstances(beacons []rendezvous.Beacon) []mdns.ServiceInstance {
	instances := make([]mdns.ServiceInstance, len(beacons))
	for i, beacon := range beacons {
		label := hex.EncodeToString(beacon.Token[:])
		instances[i] = mdns.ServiceInstance{
			Instance: label,
			Service:  ServiceType,
			Domain:   ServiceDomain,
			Host:     label + ".local.",
			Port:     c.listenPort,
			Text:     beaconTXT(beacon.Hint, c.listenPort),
		}
	}
	return instances
}

// rememberAdvertised records the labels currently registered.
func (c *Controller) rememberAdvertised(beacons []rendezvous.Beacon) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	for _, beacon := range beacons {
		c.advertised[hex.EncodeToString(beacon.Token[:])] = struct{}{}
	}
}

// rotateInstances replaces the advertised instances with the current
// beacons: each stale token label unregisters and each fresh one registers.
func (c *Controller) rotateInstances(conn *mdns.Conn) {
	// Mint the current beacons and diff them against the live labels.
	beacons := c.set.Advertise(encodeHintPayload(c.localPeer, c.listenPort), time.Now())
	fresh := make(map[string]rendezvous.Beacon, len(beacons))
	for _, beacon := range beacons {
		fresh[hex.EncodeToString(beacon.Token[:])] = beacon
	}

	// Unregister the labels whose tokens rotated out, outside the lock.
	c.mtx.Lock()
	stale := make([]string, 0, len(c.advertised))
	for label := range c.advertised {
		if _, ok := fresh[label]; !ok {
			stale = append(stale, label)
			delete(c.advertised, label)
		}
	}
	c.mtx.Unlock()
	for _, label := range stale {
		conn.Unregister(label, ServiceType)
	}

	// Register each new token label outside the lock.
	for label, beacon := range fresh {
		c.mtx.Lock()
		_, exists := c.advertised[label]
		c.mtx.Unlock()
		if exists {
			continue
		}
		if err := conn.Register(mdns.ServiceInstance{
			Instance: label,
			Service:  ServiceType,
			Domain:   ServiceDomain,
			Host:     label + ".local.",
			Port:     c.listenPort,
			Text:     beaconTXT(beacon.Hint, c.listenPort),
		}); err != nil {
			c.le.WithError(err).WithField("label", label).Warn("failed to register mdns instance")
			continue
		}
		c.mtx.Lock()
		c.advertised[label] = struct{}{}
		c.mtx.Unlock()
	}
}

// beaconTXT builds one beacon's TXT record: the sealed peer ID hint and
// the UDP listen port. An outsider sees only ciphertext and a port.
func beaconTXT(hint []byte, port uint16) []mdns.TXTEntry {
	return []mdns.TXTEntry{
		mdns.NewTXTString(txtHintKey, base64.StdEncoding.EncodeToString(hint)),
		mdns.NewTXTString(txtPortKey, strconv.Itoa(int(port))),
	}
}

// handleBeacon matches one discovered service instance against the token
// table and dials the peer it names. The instance label is the scope's
// token and the TXT carries the sealed hint (peer ID and authenticated port).
func (c *Controller) handleBeacon(ctx context.Context, evt mdns.ServiceEvent) {
	// Read the sealed hint from the TXT record.
	hintB64 := ""
	for _, entry := range evt.Instance.Text {
		if entry.Key == txtHintKey {
			hintB64 = string(entry.Value)
			break
		}
	}
	c.matchBeacon(ctx, evt, evt.Instance.Instance, hintB64)
}

// matchBeacon resolves one token/hint pair into a peer dial.
func (c *Controller) matchBeacon(ctx context.Context, evt mdns.ServiceEvent, tokenHex, hintB64 string) {
	// Decode the token on the stack and match before allocating for the hint.
	token, err := decodeToken(tokenHex)
	if err != nil {
		return
	}
	entry, ok := c.set.Match(token)
	if !ok {
		return
	}

	// Decode and open the token-bound AEAD hint carrying the peer ID and port.
	hint, err := base64.StdEncoding.DecodeString(hintB64)
	if err != nil {
		return
	}
	payload, ok := c.set.OpenHintForToken(entry, token, hint)
	if !ok {
		return
	}
	remote, port, ok := decodeHintPayload(payload)
	if !ok || port == 0 {
		return
	}
	if err := remote.Validate(); err != nil {
		c.le.WithError(err).Warn("discovered beacon carried an invalid peer id")
		return
	}

	// Skip the session's own announcement.
	if remote == c.localPeer {
		return
	}

	// Skip a peer this session already reaches at an equal or better path.
	if path, linked := c.linked.PeerPath(remote); linked && link.PathRank(path) >= link.PathRank(link.PathLAN) {
		return
	}

	// Break simultaneous dials by peer ID order: the lower peer dials.
	if c.localPeer > remote {
		return
	}

	// Refuse non-LAN addresses so replayed beacons cannot steer dials off-LAN.
	if !isLANAddr(evt.Addr) {
		return
	}
	address := net.JoinHostPort(evt.Addr.String(), strconv.Itoa(int(port)))

	// Apply the per-address dial cooldown before queueing the dial.
	if !c.cooldownAllow(address, time.Now()) {
		return
	}

	// Queue the dial for a bounded worker so the mDNS reader never waits
	// behind a handshake.
	select {
	case c.dials <- dialRequest{remote: remote, address: address}:
	default:
		c.le.WithField("remote-peer", remote.String()).Debug("dropped a beacon while dial workers are busy")
	}
}

// dialPeerLoop drains queued dials until ctx ends, running as one of the
// bounded dial workers.
func (c *Controller) dialPeerLoop(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case req := <-c.dials:
			c.dialPeer(ctx, req)
		}
	}
}

// dialPeer dials one matched peer over the long-lived UDP transport within
// dialTimeout so an unreachable address never pins a worker.
//
// mDNS reports a peer once per interface address, so several beacons for one
// peer can queue before any link exists. Dials to one peer's addresses start
// dialStagger apart, and the first to link cancels the rest, so a reachable
// address behind an unreachable one waits dialStagger instead of dialTimeout
// while two reachable addresses rarely both link.
func (c *Controller) dialPeer(ctx context.Context, req dialRequest) {
	// Join the peer's dial race once it is this dial's turn.
	pd, ok := c.joinPeerDials(ctx, req.remote)
	if !ok {
		return
	}
	linked := false
	defer func() { c.leavePeerDials(req.remote, pd, linked) }()

	// Skip the dial when an inbound link or an earlier dial already reaches
	// the peer at an equal or better path.
	if path, ok := c.linked.PeerPath(req.remote); ok && link.PathRank(path) >= link.PathRank(link.PathLAN) {
		return
	}

	// Bound the handshake attempt and log the outcome.
	dialCtx, cancel := context.WithTimeout(pd.ctx, dialTimeout)
	defer cancel()
	c.le.WithField("remote-peer", req.remote.String()).WithField("addr", req.address).Debug("dialing discovered peer")
	if _, err := c.dialer.DialPeerAddr(dialCtx, req.remote, req.address); err != nil {
		c.le.WithError(err).WithField("remote-peer", req.remote.String()).Debug("failed to dial discovered peer")
		return
	}
	linked = true
}

// joinPeerDials waits until remote has no dial in flight, its newest dial
// has run dialStagger, or a dial ends unlinked, then counts this dial in the
// race. It returns false if ctx ends or a dial in the race links the peer.
func (c *Controller) joinPeerDials(ctx context.Context, remote peer.ID) (*peerDials, bool) {
	for {
		c.mtx.Lock()
		pd := c.dialing[remote]
		if pd == nil {
			pdCtx, cancel := context.WithCancel(ctx)
			pd = &peerDials{ctx: pdCtx, cancel: cancel, ended: make(chan struct{})}
			c.dialing[remote] = pd
		}
		if pd.linked {
			c.mtx.Unlock()
			return nil, false
		}
		wait := dialStagger - time.Since(pd.lastStart)
		if pd.active == 0 || wait <= 0 {
			pd.active++
			pd.lastStart = time.Now()
			c.mtx.Unlock()
			return pd, true
		}
		ended := pd.ended
		c.mtx.Unlock()

		//gostyle:timer deadline
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false
		case <-ended:
		case <-timer.C:
		}
		timer.Stop()

		// A race that linked the peer may already be dropped from the map, and
		// its link may not be indexed yet, so check the race waited on.
		c.mtx.Lock()
		raceLinked := pd.linked
		c.mtx.Unlock()
		if raceLinked {
			return nil, false
		}
	}
}

// leavePeerDials ends one dial in remote's race, canceling the rest when it
// linked the peer, and drops the race after its last dial.
func (c *Controller) leavePeerDials(remote peer.ID, pd *peerDials, linked bool) {
	// Count the dial out and record a link under the controller lock.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	pd.active--
	if linked && !pd.linked {
		pd.linked = true
		pd.cancel()
	}

	// Wake joiners waiting on the stagger, and drop the finished race.
	close(pd.ended)
	pd.ended = make(chan struct{})
	if pd.active == 0 {
		pd.cancel()
		delete(c.dialing, remote)
	}
}

// cooldownAllow reports whether address may be dialed now, recording the
// attempt. The table holds at most cooldownEntries addresses.
func (c *Controller) cooldownAllow(address string, now time.Time) bool {
	// Check and record the attempt under the cooldown lock.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if last, ok := c.cooldown[address]; ok && now.Sub(last) < dialCooldownDur {
		return false
	}

	// Bound the table by dropping expired entries, then evicting the oldest if full.
	if len(c.cooldown) >= cooldownEntries {
		for addr, at := range c.cooldown {
			if now.Sub(at) >= dialCooldownDur {
				delete(c.cooldown, addr)
			}
		}
		if len(c.cooldown) >= cooldownEntries {
			var oldestAddr string
			var oldestAt time.Time
			for addr, at := range c.cooldown {
				if oldestAddr == "" || at.Before(oldestAt) {
					oldestAddr = addr
					oldestAt = at
				}
			}
			if oldestAddr != "" {
				delete(c.cooldown, oldestAddr)
			}
		}
	}
	c.cooldown[address] = now
	return true
}

// decodeToken parses a 16-character hex token without heap allocation.
func decodeToken(hexStr string) (rendezvous.Token, error) {
	// Require exact token hex length and decode directly into the stack array.
	var token rendezvous.Token
	if len(hexStr) != rendezvous.TokenSize*2 {
		return token, errors.New("invalid discovery token")
	}
	var src [rendezvous.TokenSize * 2]byte
	copy(src[:], hexStr)
	if _, err := hex.Decode(token[:], src[:]); err != nil {
		return token, errors.New("invalid discovery token")
	}
	return token, nil
}

// encodeHintPayload packs the authenticated UDP listen port and peer ID for
// AEAD sealing inside a beacon hint.
func encodeHintPayload(pid peer.ID, port uint16) []byte {
	buf := make([]byte, 2+len(pid))
	binary.BigEndian.PutUint16(buf[:2], port)
	copy(buf[2:], pid)
	return buf
}

// decodeHintPayload unpacks the authenticated UDP listen port and peer ID from
// a decrypted beacon hint payload.
func decodeHintPayload(payload []byte) (peer.ID, uint16, bool) {
	if len(payload) < 3 {
		return "", 0, false
	}
	return peer.ID(payload[2:]), binary.BigEndian.Uint16(payload[:2]), true
}

// isLANAddr reports whether addr is a local LAN address (RFC1918/ULA private,
// link-local unicast, or loopback) eligible for mDNS dial-back.
func isLANAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsMulticast() {
		return false
	}
	return addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLoopback()
}

// newMdnsLoggerFactory routes pion mDNS logging into the session logger.
func newMdnsLoggerFactory(le *logrus.Entry) mdnsLoggerFactory {
	return mdnsLoggerFactory{le: le}
}

// mdnsLoggerFactory builds loggers that forward to the session logger.
type mdnsLoggerFactory struct {
	le *logrus.Entry
}

// NewLogger returns one forwarding logger.
func (f mdnsLoggerFactory) NewLogger(name string) logging.LeveledLogger {
	return &mdnsForwardLogger{le: f.le.WithField("mdns", name)}
}

// mdnsForwardLogger forwards pion mDNS log lines.
type mdnsForwardLogger struct {
	le *logrus.Entry
}

// Trace stays silent: pion traces are per-packet noise.
func (l *mdnsForwardLogger) Trace(string) {}

// Tracef stays silent: pion traces are per-packet noise.
func (l *mdnsForwardLogger) Tracef(string, ...any) {}

// Debug logs at debug level.
func (l *mdnsForwardLogger) Debug(msg string) { l.le.Debug(msg) }

// Debugf logs a formatted debug line.
func (l *mdnsForwardLogger) Debugf(format string, args ...any) {
	l.le.Debugf(format, args...)
}

// Info logs at info level.
func (l *mdnsForwardLogger) Info(msg string) { l.le.Info(msg) }

// Infof logs a formatted info line.
func (l *mdnsForwardLogger) Infof(format string, args ...any) {
	l.le.Infof(format, args...)
}

// Warn logs at warn level.
func (l *mdnsForwardLogger) Warn(msg string) { l.le.Warn(msg) }

// Warnf logs a formatted warn line.
func (l *mdnsForwardLogger) Warnf(format string, args ...any) {
	l.le.Warnf(format, args...)
}

// Error logs at error level.
func (l *mdnsForwardLogger) Error(msg string) { l.le.Error(msg) }

// Errorf logs a formatted error line.
func (l *mdnsForwardLogger) Errorf(format string, args ...any) {
	l.le.Errorf(format, args...)
}
