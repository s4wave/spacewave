//go:build !js && !tinygo

package transport

import (
	"context"

	"github.com/s4wave/spacewave/net/discovery/lan"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
)

// udpPeerDialer adapts a running transport controller to lan.PeerDialer so
// LAN discovery dials peers over the session's long-lived UDP controller
// without restarting its listener.
type udpPeerDialer struct {
	// ctrl is the session's long-lived UDP transport controller.
	ctrl *transport_controller.Controller
}

// DialPeerAddr dials peerID at address on the underlying UDP controller.
func (d udpPeerDialer) DialPeerAddr(ctx context.Context, peerID peer.ID, address string) (link.Link, error) {
	return d.ctrl.DialPeerAddr(ctx, peerID, &dialer.DialerOpts{Address: address})
}

// _ is a type assertion
var (
	_ lan.PeerDialer  = udpPeerDialer{}
	_ lan.LinkedPeers = (*SessionTransport)(nil)
)
