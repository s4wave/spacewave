package wifiaware

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// ErrPairingBeaconTimeout is returned when an explicit nearby pairing beacon
// expires without establishing a direct PathLocal link.
var ErrPairingBeaconTimeout = errors.New("nearby pairing beacon timed out")

// PairingBeaconConfig configures one explicit user-gated nearby pairing beacon.
type PairingBeaconConfig struct {
	// Driver is the Wi-Fi Aware driver used for pairing discovery and data path.
	Driver Driver
	// PrivKey is the local session's private key for the authenticated QUIC link.
	PrivKey crypto.PrivKey
	// Role selects whether this side is offering or joining.
	Role PairingRole
	// Timeout bounds how long the pairing beacon stays active. Zero defaults
	// to PairingBeaconTimeout (10 minutes); values above PairingBeaconTimeout
	// are clamped to PairingBeaconTimeout.
	Timeout time.Duration
}

// PairingLink holds the direct PathLocal link established by a nearby pairing
// beacon together with the cleanup function that tears down its temporary
// pairing transport once pairing completes.
type PairingLink struct {
	// Link is the authenticated PathLocal QUIC link to hand to pairing.Engine.StartDirect.
	Link link.Link
	// RemotePeerID is the authenticated remote peer identity.
	RemotePeerID peer.ID
	// Release closes the temporary pairing transport once enrollment finishes.
	Release func()
}

// pairingLinkHandler captures the first established PathLocal link on a
// temporary nearby pairing transport.
type pairingLinkHandler struct {
	once   sync.Once
	linkCh chan link.Link
}

// HandleLinkEstablished delivers the first established link to linkCh.
func (h *pairingLinkHandler) HandleLinkEstablished(lnk link.Link) {
	h.once.Do(func() {
		h.linkCh <- lnk
	})
}

// HandleLinkLost is a no-op because the caller owns the returned link lifecycle.
func (h *pairingLinkHandler) HandleLinkLost(link.Link) {}

// RunPairingBeacon activates an explicit, user-gated nearby pairing beacon
// over Wi-Fi Aware for at most PairingBeaconTimeout (10 minutes). It publishes
// PairingServiceName, subscribes for a complementary nearby peer, establishes
// an authenticated PathLocal QUIC link over NAN, and cancels the beacon
// immediately upon link establishment, timeout, or context cancellation.
func RunPairingBeacon(ctx context.Context, le *logrus.Entry, conf PairingBeaconConfig) (*PairingLink, error) {
	// Validate inputs and enforce the 10-minute maximum beacon lifetime.
	if conf.Driver == nil {
		return nil, ErrUnsupported
	}
	if conf.PrivKey == nil {
		return nil, errors.New("pairing beacon requires local private key")
	}
	if conf.Role != PairingRoleOffer && conf.Role != PairingRoleJoin {
		return nil, errors.New("pairing beacon requires offer or join role")
	}
	timeout := conf.Timeout
	if timeout <= 0 || timeout > PairingBeaconTimeout {
		timeout = PairingBeaconTimeout
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := conf.Driver.Available(ctx); err != nil {
		return nil, err
	}

	// Open a short-lived pairing transport bound to its own ephemeral NAN port
	// so unpaired peers never touch SessionTransport's authorized transport.
	tptCtx, tptCancel := context.WithCancel(context.Background())
	handler := &pairingLinkHandler{linkCh: make(chan link.Link, 1)}
	tpt, err := NewTransport(tptCtx, le, conf.PrivKey, handler, nil, 0, conf.Driver, nil)
	if err != nil {
		tptCancel()
		return nil, err
	}
	go func() {
		_ = tpt.Execute(tptCtx)
	}()
	cleanupTransport := func() {
		tptCancel()
		_ = tpt.Close()
	}

	// Derive the bound port and encode the explicit pairing service info.
	port, err := udpPortFromAddr(tpt.LocalAddr())
	if err != nil {
		cleanupTransport()
		return nil, err
	}
	localPeer := tpt.GetPeerID()
	info, err := EncodePairingServiceInfo(PairingAdvertisement{
		Role:   conf.Role,
		Port:   port,
		PeerID: localPeer,
	})
	if err != nil {
		cleanupTransport()
		return nil, err
	}

	// Publish the explicit pairing beacon under the bounded beacon timeout.
	if err := ctx.Err(); err != nil {
		cleanupTransport()
		return nil, err
	}
	beaconCtx, beaconCancel := context.WithTimeout(ctx, timeout)
	defer beaconCancel()
	cancelPub, err := conf.Driver.Publish(beaconCtx, ServiceSpec{
		ServiceName: PairingServiceName,
		ServiceInfo: info,
	})
	if err != nil {
		cleanupTransport()
		return nil, err
	}
	defer cancelPub()

	// Subscribe to complementary nearby pairing beacons on the NAN radio.
	matchedCh := make(chan DiscoveredPeer, 4)
	cancelSub, err := conf.Driver.Subscribe(beaconCtx, PairingServiceName, func(dp DiscoveredPeer) {
		select {
		case matchedCh <- dp:
		default:
		}
	})
	if err != nil {
		cleanupTransport()
		return nil, err
	}
	defer cancelSub()

	// Wait for either an incoming PathLocal link or a complementary peer to dial.
	dialed := make(map[peer.ID]struct{})
	for {
		select {
		case lnk := <-handler.linkCh:
			return &PairingLink{
				Link:         lnk,
				RemotePeerID: lnk.GetRemotePeer(),
				Release:      cleanupTransport,
			}, nil
		case dp := <-matchedCh:
			adv, err := DecodePairingServiceInfo(dp.ServiceInfo)
			if err != nil || adv.PeerID == localPeer || adv.Role == conf.Role {
				continue
			}
			// Only the joining side initiates the dial so both sides don't race.
			if conf.Role != PairingRoleJoin {
				continue
			}
			if _, seen := dialed[adv.PeerID]; seen {
				continue
			}
			dialed[adv.PeerID] = struct{}{}
			go func(handle string, target PairingAdvertisement) {
				addr, err := conf.Driver.OpenDataPath(beaconCtx, handle)
				if err != nil {
					le.WithError(err).Debug("wifiaware pairing open data path failed")
					return
				}
				dialAddr := addrWithPort(addr, target.Port)
				if _, _, err := tpt.DialPeer(beaconCtx, target.PeerID, dialAddr); err != nil && beaconCtx.Err() == nil {
					le.WithError(err).Debug("wifiaware pairing dial failed")
				}
			}(dp.PeerHandle, adv)
		case <-beaconCtx.Done():
			cleanupTransport()
			if errors.Is(beaconCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				return nil, ErrPairingBeaconTimeout
			}
			return nil, beaconCtx.Err()
		}
	}
}

// udpPortFromAddr extracts a non-zero uint16 UDP port from addr.
func udpPortFromAddr(addr net.Addr) (uint16, error) {
	// Fast path for *net.UDPAddr.
	if ua, ok := addr.(*net.UDPAddr); ok {
		if ua.Port <= 0 || ua.Port > 65535 {
			return 0, errors.Errorf("invalid udp port %d", ua.Port)
		}
		return uint16(ua.Port), nil //nolint:gosec // bounds checked above.
	}

	// Fall back to net.SplitHostPort.
	_, portStr, err := net.SplitHostPort(addr.String())
	if err != nil {
		return 0, errors.Wrap(err, "parse local udp port")
	}
	port, err := net.LookupPort("udp", portStr)
	if err != nil || port <= 0 || port > 65535 {
		return 0, errors.Errorf("invalid udp port %q", portStr)
	}
	return uint16(port), nil //nolint:gosec // bounds checked above.
}
