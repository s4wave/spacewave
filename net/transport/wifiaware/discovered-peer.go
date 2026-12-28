package wifiaware

// DiscoveredPeer describes a peer matched by an active NAN subscription.
type DiscoveredPeer struct {
	// ServiceName is the matched NAN service name.
	ServiceName string
	// PeerHandle is the driver-scoped identifier used to open a NAN Data Path.
	PeerHandle string
	// ServiceInfo is the service-specific info payload advertised by the peer.
	ServiceInfo []byte
}
