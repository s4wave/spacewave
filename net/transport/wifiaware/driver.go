// Package wifiaware implements a Wi-Fi Aware (NAN) transport and discovery
// layer that wraps IPv6 link-local packet connections in pconn.Transport and
// reports link.PathLocal.
package wifiaware

import (
	"context"
	"net"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
)

// TransportType is the transport type identifier for Wi-Fi Aware links.
const TransportType = "wifiaware"

// ControllerID is the controllerbus controller ID for Wi-Fi Aware.
const ControllerID = "bifrost/wifiaware"

// Version is the controller version of the Wi-Fi Aware transport.
var Version = controller.MustParseVersion("0.0.1")

// ServiceName is the NAN service name used for rotating-HMAC peer discovery.
const ServiceName = "spacewave"

// PairingServiceName is the NAN service name used for explicit user-gated
// nearby pairing beacons.
const PairingServiceName = "spacewave-pair"

// PairingBeaconTimeout is the hard upper bound on how long an explicit nearby
// pairing beacon remains active before timing out automatically.
const PairingBeaconTimeout = 10 * time.Minute

// MaxServiceInfoSize is the maximum Wi-Fi Aware Service Specific Info length.
const MaxServiceInfoSize = 255

// ErrUnsupported is returned on platforms or hardware without Wi-Fi Aware
// support. Callers treat it as a clean non-fatal degradation so
// SessionTransport.Ready() is never delayed.
var ErrUnsupported = errors.New("wi-fi aware is not supported on this platform or hardware")

// ServiceSpec describes a NAN service publication.
type ServiceSpec struct {
	// ServiceName is the NAN service name to publish.
	ServiceName string
	// ServiceInfo is the compact service-specific info payload (<= 255 bytes).
	ServiceInfo []byte
	// MatchFilter is an optional NAN match filter.
	MatchFilter []byte
}

// DiscoveredPeer describes a peer matched by an active NAN subscription.
type DiscoveredPeer struct {
	// ServiceName is the matched NAN service name.
	ServiceName string
	// PeerHandle is the driver-scoped identifier used to open a NAN Data Path.
	PeerHandle string
	// ServiceInfo is the service-specific info payload advertised by the peer.
	ServiceInfo []byte
}

// Driver abstracts platform-specific Wi-Fi Aware (NAN) hardware discovery and
// NAN Data Path (NDP) setup.
type Driver interface {
	// Available reports whether Wi-Fi Aware is supported and usable on this
	// host. It returns ErrUnsupported when unavailable.
	Available(ctx context.Context) error
	// Start ensures the NAN data interface is ready and returns a bound IPv6
	// link-local PacketConn for QUIC traffic. Repeated calls bind distinct
	// ephemeral ports on the same NAN data interface.
	Start(ctx context.Context) (net.PacketConn, error)
	// Publish advertises spec over NAN until the returned cancel function is
	// called or the driver closes.
	Publish(ctx context.Context, spec ServiceSpec) (func(), error)
	// Subscribe listens for NAN services matching serviceName and invokes
	// onMatch for each discovered peer until the returned cancel function is
	// called or the driver closes.
	Subscribe(ctx context.Context, serviceName string, onMatch func(DiscoveredPeer)) (func(), error)
	// OpenDataPath establishes a NAN Data Path (NDP) to peerHandle and returns
	// the peer's IPv6 link-local address on the NAN data interface.
	OpenDataPath(ctx context.Context, peerHandle string) (net.Addr, error)
	// ResolveAddr parses an address string produced by OpenDataPath into a
	// net.Addr usable with PacketConns returned by Start.
	ResolveAddr(addr string) (net.Addr, error)
	// Close tears down active publications, subscriptions, and data paths.
	Close() error
}
