package wifiaware

import (
	"context"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

const (
	// dialCooldownDur bounds how often one remote NAN peer handle is dialed.
	dialCooldownDur = 15 * time.Second
	// cooldownEntries bounds the per-handle dial cooldown table.
	cooldownEntries = 64
	// dialWorkers bounds concurrent NAN data-path + QUIC dial handshakes.
	dialWorkers = 4
	// dialQueueSize bounds pending discovered peers waiting for a dial worker.
	dialQueueSize = 64
	// dialTimeout bounds each NAN data-path + QUIC dial attempt.
	dialTimeout = 10 * time.Second
	// publishRefreshInterval refreshes rotating-HMAC NAN beacons for epoch rollover.
	//
	// //gostyle:timer external
	publishRefreshInterval = time.Minute
)

// PeerDialer dials one discovered peer's NAN link-local address on the
// long-lived Wi-Fi Aware transport controller.
type PeerDialer interface {
	// DialPeerAddr dials peerID at address and returns the established link.
	DialPeerAddr(ctx context.Context, peerID peer.ID, address string) (link.Link, error)
}

// LinkedPeers reports each peer's current best live link path class.
type LinkedPeers interface {
	// PeerPath returns the remote peer's current best path class, and whether
	// any live link to it exists.
	PeerPath(remote peer.ID) (link.Path, bool)
}

// discoveryDialReq carries one matched NAN peer to the bounded dial workers.
type discoveryDialReq struct {
	peerHandle string
	peerID     peer.ID
	port       uint16
}

// DiscoveryController advertises rotating-HMAC rendezvous beacons over NAN and
// dials matching peers over the session's Wi-Fi Aware transport.
type DiscoveryController struct {
	le         *logrus.Entry
	driver     Driver
	set        *rendezvous.Set
	localPeer  peer.ID
	listenPort uint16
	dialer     PeerDialer
	linked     LinkedPeers

	mtx       sync.Mutex
	cooldown  map[string]time.Time
	cooldownD time.Duration
	dials     chan discoveryDialReq
}

// NewDiscoveryController builds a Wi-Fi Aware rotating-HMAC discovery
// controller bound to driver, set, and dialer.
func NewDiscoveryController(
	le *logrus.Entry,
	driver Driver,
	set *rendezvous.Set,
	localPeer peer.ID,
	listenPort uint16,
	dialer PeerDialer,
	linked LinkedPeers,
) *DiscoveryController {
	return &DiscoveryController{
		le:         le,
		driver:     driver,
		set:        set,
		localPeer:  localPeer,
		listenPort: listenPort,
		dialer:     dialer,
		linked:     linked,
		cooldown:   make(map[string]time.Time),
		cooldownD:  dialCooldownDur,
		dials:      make(chan discoveryDialReq, dialQueueSize),
	}
}

// SetDialCooldown overrides the per-handle dial cooldown duration. Intended
// for tests verifying fast range-drop recovery.
func (c *DiscoveryController) SetDialCooldown(d time.Duration) {
	c.mtx.Lock()
	c.cooldownD = d
	c.mtx.Unlock()
}

// Execute runs NAN service publication and subscription until ctx ends.
func (c *DiscoveryController) Execute(ctx context.Context) error {
	// Verify driver availability before starting subscriptions or workers.
	if c.driver == nil || c.set == nil {
		return ErrUnsupported
	}
	if err := c.driver.Available(ctx); err != nil {
		return err
	}

	// Subscribe to rotating-HMAC rendezvous beacons on the NAN radio.
	cancelSub, err := c.driver.Subscribe(ctx, ServiceName, func(dp DiscoveredPeer) {
		c.handleDiscovered(dp)
	})
	if err != nil {
		return err
	}
	defer cancelSub()

	// Start bounded dial workers that open NAN data paths and dial QUIC.
	var wg sync.WaitGroup
	for range dialWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.runDialWorker(ctx)
		}()
	}
	defer wg.Wait()

	// Publish initial beacons and cancel them when discovery stops.
	cancelPubs := c.republish(ctx)
	defer func() {
		for _, fn := range cancelPubs {
			fn()
		}
	}()

	// Refresh publications on rendezvous set changes or periodic epoch ticks.
	//gostyle:timer external
	ticker := time.NewTicker(publishRefreshInterval)
	defer ticker.Stop()
	for {
		changeCh := c.set.WaitChange()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changeCh:
			for _, fn := range cancelPubs {
				fn()
			}
			cancelPubs = c.republish(ctx)
		case <-ticker.C:
			c.set.Refresh(time.Now())
			for _, fn := range cancelPubs {
				fn()
			}
			cancelPubs = c.republish(ctx)
		}
	}
}

// republish advertises one NAN publication per live rendezvous beacon.
func (c *DiscoveryController) republish(ctx context.Context) []func() {
	// Mint current-epoch beacons with the authenticated port and local peer ID.
	now := time.Now()
	c.set.Refresh(now)
	payload := EncodeRendezvousPayload(c.listenPort, c.localPeer)
	beacons := c.set.Advertise(payload, now)

	// Publish each beacon over the NAN driver and collect cancel functions.
	cancels := make([]func(), 0, len(beacons))
	for _, b := range beacons {
		info, err := EncodeRendezvousServiceInfo(b)
		if err != nil {
			c.le.WithError(err).Debug("skip oversized wifiaware beacon")
			continue
		}
		cancel, err := c.driver.Publish(ctx, ServiceSpec{
			ServiceName: ServiceName,
			ServiceInfo: info,
		})
		if err != nil {
			c.le.WithError(err).Debug("wifiaware publish failed")
			continue
		}
		cancels = append(cancels, cancel)
	}
	return cancels
}

// handleDiscovered validates one received NAN beacon and queues a dial when it
// matches a shared Space or Account rendezvous key.
func (c *DiscoveryController) handleDiscovered(dp DiscoveredPeer) {
	// Decode the token and match it against the lock-free rendezvous table.
	token, hint, err := DecodeRendezvousServiceInfo(dp.ServiceInfo)
	if err != nil {
		return
	}
	entry, ok := c.set.Match(token)
	if !ok {
		return
	}

	// Open the token-bound AEAD hint and validate the remote peer identity.
	payload, ok := c.set.OpenHintForToken(entry, token, hint)
	if !ok {
		return
	}
	port, remotePeer, err := DecodeRendezvousPayload(payload)
	if err != nil || remotePeer == c.localPeer {
		return
	}

	// Skip peers already linked at PathLocal and enforce per-handle cooldown.
	if c.linked != nil {
		if path, linked := c.linked.PeerPath(remotePeer); linked && link.PathRank(path) >= link.PathRank(link.PathLocal) {
			return
		}
	}
	if !c.allowDial(dp.PeerHandle, time.Now()) {
		return
	}

	// Enqueue the dial request without blocking the NAN subscription callback.
	select {
	case c.dials <- discoveryDialReq{peerHandle: dp.PeerHandle, peerID: remotePeer, port: port}:
	default:
	}
}

// allowDial enforces a bounded per-handle cooldown to prevent dial storms.
func (c *DiscoveryController) allowDial(handle string, now time.Time) bool {
	// Check existing cooldown entry under the lock.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if last, ok := c.cooldown[handle]; ok && now.Sub(last) < c.cooldownD {
		return false
	}

	// Evict the oldest entry when the cooldown table reaches its cap.
	if len(c.cooldown) >= cooldownEntries {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range c.cooldown {
			if oldestKey == "" || v.Before(oldestTime) {
				oldestKey, oldestTime = k, v
			}
		}
		delete(c.cooldown, oldestKey)
	}
	c.cooldown[handle] = now
	return true
}

// runDialWorker opens NAN data paths and dials QUIC for queued requests.
func (c *DiscoveryController) runDialWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-c.dials:
			c.dialMatchedPeer(ctx, req)
		}
	}
}

// dialMatchedPeer opens a NAN data path to req and dials its authenticated port.
func (c *DiscoveryController) dialMatchedPeer(ctx context.Context, req discoveryDialReq) {
	// Skip dialing if another path already established PathLocal meanwhile.
	if c.linked != nil {
		if path, linked := c.linked.PeerPath(req.peerID); linked && link.PathRank(path) >= link.PathRank(link.PathLocal) {
			return
		}
	}

	// Open the NAN data path and dial the peer within dialTimeout.
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	addr, err := c.driver.OpenDataPath(dialCtx, req.peerHandle)
	if err != nil {
		c.le.WithError(err).WithField("peer-handle", req.peerHandle).Debug("wifiaware open data path failed")
		return
	}
	dialAddr := addrWithPort(addr, req.port)
	if _, err := c.dialer.DialPeerAddr(dialCtx, req.peerID, dialAddr); err != nil && dialCtx.Err() == nil {
		c.le.WithError(err).WithField("remote-peer", req.peerID.String()).Debug("wifiaware dial peer failed")
	}
}

// addrWithPort returns addr formatted with port replacing any zero or previous
// UDP port while preserving IPv6 link-local zone identifiers.
func addrWithPort(addr net.Addr, port uint16) string {
	// Rewrite *net.UDPAddr directly to preserve IPv6 zone strings cleanly.
	if ua, ok := addr.(*net.UDPAddr); ok {
		cp := *ua
		cp.Port = int(port)
		return cp.String()
	}

	// Fall back to splitting host and port from addr.String().
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port)))
}
