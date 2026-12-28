package wifiaware

import (
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
)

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
