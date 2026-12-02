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
	"encoding/hex"
	"fmt"
	"net"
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

// dialWorkers bounds how many discovered-peer dials run at once, so a burst
// of beacons never opens an unbounded number of handshakes.
const dialWorkers = 4

// dialQueueSize bounds the beacons waiting for a dial worker.
const dialQueueSize = 64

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
	// includeLoopback advertises on loopback interfaces too, for hosts with
	// no other interface and for tests.
	includeLoopback bool
	// ifaces overrides the interfaces discovery uses, or nil for all.
	ifaces []net.Interface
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

// Option configures one LAN discovery controller.
type Option any

// WithIncludeLoopback advertises and browses on loopback interfaces, for
// hosts with no other interface and for tests.
func WithIncludeLoopback(include bool) Option {
	return includeLoopbackOption{include}
}

// includeLoopbackOption sets the loopback interface inclusion.
type includeLoopbackOption struct{ include bool }

// WithInterfaces overrides the interfaces discovery advertises and browses
// on, for tests.
func WithInterfaces(ifaces ...net.Interface) Option {
	return interfacesOption{ifaces}
}

// interfacesOption sets the interface override.
type interfacesOption struct{ ifaces []net.Interface }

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
	opts ...Option,
) *Controller {
	// Apply the controller options.
	c := &Controller{
		le:         le.WithField("discovery", "lan"),
		set:        set,
		localPeer:  localPeer,
		listenPort: listenPort,
		dialer:     dialer,
		linked:     linked,
		cooldown:   make(map[string]time.Time),
		advertised: make(map[string]struct{}),
		dials:      make(chan dialRequest, dialQueueSize),
	}
	for _, opt := range opts {
		switch o := opt.(type) {
		case includeLoopbackOption:
			c.includeLoopback = o.include
		case interfacesOption:
			c.ifaces = o.ifaces
		}
	}
	return c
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
	serverOpts := []mdns.ServerOption{
		mdns.WithIncludeLoopback(c.includeLoopback),
		mdns.WithLoggerFactory(newMdnsLoggerFactory(c.le)),
	}
	if c.ifaces != nil {
		serverOpts = append(serverOpts, mdns.WithInterfaces(c.ifaces...))
	}
	conn, err := mdns.NewServer(ipv4.NewPacketConn(l4), ipv6.NewPacketConn(l6), serverOpts...)
	if err != nil {
		return errors.Wrap(err, "start mdns server")
	}
	defer conn.Close()

	// Publish one service instance per live scope, labeled by that scope's
	// current token, so no record name or label ever carries a cleartext
	// peer, account, or space identity.
	beacons := c.set.Advertise([]byte(c.localPeer), time.Now())
	instances := c.serviceInstances(beacons)
	for i := range instances {
		if err := conn.Register(instances[i]); err != nil {
			return errors.Wrap(err, "register mdns service")
		}
	}
	c.rememberAdvertised(beacons)

	// Run the bounded dial workers that own each handshake.
	var wg sync.WaitGroup
	defer wg.Wait()
	for range dialWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.dialPeerLoop(ctx)
		}()
	}

	// Route each discovered peer through the beacon handler.
	conn.OnServiceDiscovered(func(evt mdns.ServiceEvent) {
		c.handleBeacon(ctx, evt)
	})

	// Browse for peers and refresh the announcement until ctx ends.
	browseCtx, cancelBrowse := context.WithCancel(ctx)
	defer cancelBrowse()
	errCh := make(chan error, 2)
	go func() {
		errCh <- conn.Browse(browseCtx, ServiceType+"."+ServiceDomain)
	}()

	// The announcement refresh is a radio-side timer: the mDNS peers have
	// no revision to watch, so a periodic re-announce keeps fresh tokens
	// visible to neighbors that missed the last one.
	//gostyle:timer external
	ticker := time.NewTicker(announceEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cancelBrowse()
			return nil
		case err := <-errCh:
			if err != nil && ctx.Err() == nil {
				return errors.Wrap(err, "browse mdns services")
			}
			return nil
		case <-ticker.C:
			// Rotate the instance labels and TXT to the current tokens so
			// new neighbors see fresh tokens.
			c.rotateInstances(conn)
		}
	}
}

// serviceInstances builds one service instance per beacon, labeled by the
// beacon's token and carrying the sealed hint and listen port.
func (c *Controller) serviceInstances(beacons []rendezvous.Beacon) []mdns.ServiceInstance {
	instances := make([]mdns.ServiceInstance, len(beacons))
	for i, beacon := range beacons {
		label := fmt.Sprintf("%x", beacon.Token)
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
		c.advertised[fmt.Sprintf("%x", beacon.Token)] = struct{}{}
	}
}

// rotateInstances replaces the advertised instances with the current
// beacons: each stale token label unregisters and each fresh one registers.
func (c *Controller) rotateInstances(conn *mdns.Conn) {
	// Mint the current beacons and diff them against the live labels.
	beacons := c.set.Advertise([]byte(c.localPeer), time.Now())
	fresh := make(map[string]rendezvous.Beacon, len(beacons))
	for _, beacon := range beacons {
		fresh[fmt.Sprintf("%x", beacon.Token)] = beacon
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
// token and the TXT carries the sealed hint and listen port.
func (c *Controller) handleBeacon(ctx context.Context, evt mdns.ServiceEvent) {
	// Read the port and hint from the TXT record.
	port, hintB64 := "", ""
	for _, entry := range evt.Instance.Text {
		switch entry.Key {
		case txtPortKey:
			port = string(entry.Value)
		case txtHintKey:
			hintB64 = string(entry.Value)
		}
	}
	c.matchBeacon(ctx, evt, evt.Instance.Instance, hintB64, port)
}

// matchBeacon resolves one token/hint pair into a peer dial.
func (c *Controller) matchBeacon(ctx context.Context, evt mdns.ServiceEvent, tokenHex, hintB64, port string) {
	// Decode the token and the sealed hint.
	token, err := decodeToken(tokenHex)
	if err != nil {
		return
	}
	hint, err := base64.StdEncoding.DecodeString(hintB64)
	if err != nil {
		return
	}

	// Match the token against the live scope table.
	entry, ok := c.set.Match(token)
	if !ok {
		return
	}

	// Open the sealed peer ID hint.
	peerIDBytes, ok := c.set.OpenHint(entry, hint)
	if !ok {
		return
	}
	remote := peer.ID(peerIDBytes)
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

	// Resolve the dial-back address from the event and the port.
	if port == "" {
		return
	}
	host := evt.Addr.String()
	if host == "" {
		return
	}
	address := net.JoinHostPort(host, port)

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

// dialPeer dials one matched peer over the long-lived UDP transport.
func (c *Controller) dialPeer(ctx context.Context, req dialRequest) {
	// Dial the peer and log the outcome.
	c.le.WithField("remote-peer", req.remote.String()).WithField("addr", req.address).Debug("dialing discovered peer")
	if _, err := c.dialer.DialPeerAddr(ctx, req.remote, req.address); err != nil {
		c.le.WithError(err).WithField("remote-peer", req.remote.String()).Debug("failed to dial discovered peer")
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

	// Bound the table by dropping expired entries first.
	if len(c.cooldown) >= cooldownEntries {
		for addr, at := range c.cooldown {
			if now.Sub(at) >= dialCooldownDur {
				delete(c.cooldown, addr)
			}
		}
	}
	c.cooldown[address] = now
	return true
}

// decodeToken parses a 16-character hex token.
func decodeToken(hexStr string) (rendezvous.Token, error) {
	// Decode the hex digits into the token's bytes.
	var token rendezvous.Token
	raw, err := hex.DecodeString(hexStr)
	if err != nil || len(raw) != rendezvous.TokenSize {
		return token, errors.New("invalid discovery token")
	}
	copy(token[:], raw)
	return token, nil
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
