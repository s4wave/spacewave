// Package lan discovers enrolled peers on a shared local network and dials
// them over one long-lived UDP transport, without broadcasting any cleartext
// identity.
//
// Each peer advertises one DNS-SD service instance per live rendezvous
// scope, labeled by the scope's rotating token, whose TXT record carries an
// AEAD-sealed hint of the sender's peer ID and UDP listen port bound to that
// token. Nothing else in the record varies by device: the SRV port is a
// constant, so no cleartext field links a device across epochs. A matching
// peer opens the hint, skips peers it already reaches at an equal or better
// link path, breaks simultaneous dials by peer ID order, and dials the sealed
// port through the session's long-lived UDP transport without restarting its
// listener. The browser keeps no per-instance state (see browse.go), and a
// bounded per-address cooldown keeps replayed beacons from causing a dial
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
	"sync/atomic"
	"time"

	"github.com/pion/logging"
	"github.com/pion/mdns/v2"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/common/dialrace"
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

// srvPort is the constant SRV port every instance carries. The real listen
// port travels only inside the sealed hint; 9 is the discard port.
const srvPort = 9

// dialCooldownDur bounds how often one remote address is dialed after a
// beacon, so repeated announcements never cause a dial storm.
const dialCooldownDur = 30 * time.Second

// cooldownEntries bounds the per-address dial cooldown table. A full table
// refuses new addresses until entries expire, so replaying a captured beacon
// from many spoofed source addresses dials at most this many addresses per
// dialCooldownDur.
const cooldownEntries = 64

// dialWorkers bounds how many discovered-peer dials run at once, so a burst
// of beacons never opens an unbounded number of handshakes.
const dialWorkers = 4

// dialQueueSize bounds the beacons waiting for a dial worker.
const dialQueueSize = 64

// dialTimeout bounds each discovered-peer handshake so blackholed addresses
// cannot pin dial workers.
const dialTimeout = 10 * time.Second

// announceEvery is how often the advertised instances advance to the
// current token epoch.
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

	// mtx guards the cooldown table.
	mtx sync.Mutex
	// cooldown records when each address was last dialed, bounded to
	// cooldownEntries entries.
	cooldown map[string]time.Time
	// advertised tracks the live instance labels, guarded by mtx.
	advertised map[string]struct{}
	// races staggers dials to each peer's addresses, shared with every other
	// dialer on the same UDP transport.
	races *dialrace.Group[peer.ID]
	// dials carries matched beacons to the bounded dial workers.
	dials chan dialRequest
	// browseReset resets the browse backoff on unlinked peer activity.
	browseReset atomic.Bool
}

// dialRequest is one matched beacon waiting for a dial worker.
type dialRequest struct {
	// remote is the discovered peer.
	remote peer.ID
	// address is the host:port to dial.
	address string
}

// NewController constructs a LAN discovery controller. set supplies the
// tokens to advertise and match; dialer and linked come from the session's
// long-lived UDP transport; races is shared with every other dialer on that
// transport; listenPort is the port advertised for dial-back.
func NewController(
	le *logrus.Entry,
	set *rendezvous.Set,
	localPeer peer.ID,
	listenPort uint16,
	dialer PeerDialer,
	linked LinkedPeers,
	races *dialrace.Group[peer.ID],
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
		races:      races,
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

	// Browse for peers with the stateless browser, joining it on exit.
	browseDone := make(chan struct{})
	defer func() { <-browseDone }()
	go func() {
		defer close(browseDone)
		if err := c.browse(ctx); err != nil {
			c.le.WithError(err).Warn("lan discovery browse stopped")
		}
	}()

	// The announcement refresh is a radio-side timer: the mDNS peers have
	// no revision to watch, so a periodic pass advances the token epoch and
	// keeps fresh tokens visible.
	//gostyle:timer external
	ticker := time.NewTicker(announceEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-setChanged:
			// Re-arm the watch before reading the new snapshot so concurrent
			// Space mounts, unmounts, or key rotations trigger another pass.
			setChanged = c.set.WaitChange()
			c.rotateInstances(conn)
		case <-ticker.C:
			// Advance the token epoch window and rotate the mDNS labels.
			c.set.Refresh(time.Now())
			setChanged = c.set.WaitChange()
			c.rotateInstances(conn)
		}
	}
}

// serviceInstances builds one service instance per beacon.
func (c *Controller) serviceInstances(beacons []rendezvous.Beacon) []mdns.ServiceInstance {
	instances := make([]mdns.ServiceInstance, len(beacons))
	for i, beacon := range beacons {
		instances[i] = beaconInstance(beacon)
	}
	return instances
}

// beaconInstance builds one beacon's service instance, labeled by the
// beacon's token and carrying only the sealed hint and the constant SRV port.
func beaconInstance(beacon rendezvous.Beacon) mdns.ServiceInstance {
	label := hex.EncodeToString(beacon.Token[:])
	return mdns.ServiceInstance{
		Instance: label,
		Service:  ServiceType,
		Domain:   ServiceDomain,
		Host:     label + ".local.",
		Port:     srvPort,
		Text:     beaconTXT(beacon.Hint),
	}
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
		if err := conn.Register(beaconInstance(beacon)); err != nil {
			c.le.WithError(err).WithField("label", label).Warn("failed to register mdns instance")
			continue
		}
		c.mtx.Lock()
		c.advertised[label] = struct{}{}
		c.mtx.Unlock()
	}
}

// beaconTXT builds one beacon's TXT record: the sealed hint alone. An
// outsider sees only ciphertext.
func beaconTXT(hint []byte) []mdns.TXTEntry {
	return []mdns.TXTEntry{
		mdns.NewTXTString(txtHintKey, base64.StdEncoding.EncodeToString(hint)),
	}
}

// matchBeacon resolves one token/hint pair, received from the LAN address
// from, into a peer dial. The token is the instance label and the hint
// carries the authenticated peer ID and listen port.
func (c *Controller) matchBeacon(from netip.Addr, tokenHex, hintB64 string) {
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
	payload, ok := c.set.OpenHint(entry, token, hint)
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
	if !isLANAddr(from) {
		return
	}
	address := net.JoinHostPort(from.String(), strconv.Itoa(int(port)))

	// Apply the per-address dial cooldown before queueing the dial.
	c.browseReset.Store(true)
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
// peer can queue before any link exists. The dial races stagger them and stop
// once one links; see dialrace.
func (c *Controller) dialPeer(ctx context.Context, req dialRequest) {
	// Join the peer's dial race once it is this dial's turn.
	tk, _ := c.races.Join(ctx, req.remote)
	if tk == nil {
		return
	}
	linked := false
	defer func() { tk.Done(linked) }()

	// Skip the dial when an inbound link or an earlier dial already reaches
	// the peer at an equal or better path.
	if path, ok := c.linked.PeerPath(req.remote); ok && link.PathRank(path) >= link.PathRank(link.PathLAN) {
		return
	}

	// Bound the handshake attempt and log the outcome.
	dialCtx, cancel := context.WithTimeout(tk.Context(), dialTimeout)
	defer cancel()
	c.le.WithField("remote-peer", req.remote.String()).WithField("addr", req.address).Debug("dialing discovered peer")
	if _, err := c.dialer.DialPeerAddr(dialCtx, req.remote, req.address); err != nil {
		c.le.WithError(err).WithField("remote-peer", req.remote.String()).Debug("failed to dial discovered peer")
		return
	}
	linked = true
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

	// Bound the table by dropping expired entries, then refuse a new address
	// while it is still full. Evicting a live entry instead would let each
	// spoofed address buy a fresh dial.
	if len(c.cooldown) >= cooldownEntries {
		for addr, at := range c.cooldown {
			if now.Sub(at) >= dialCooldownDur {
				delete(c.cooldown, addr)
			}
		}
		if len(c.cooldown) >= cooldownEntries {
			return false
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
