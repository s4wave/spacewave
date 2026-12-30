package transport_controller

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
)

// testDialTransport is a transport whose dials the test answers.
type testDialTransport struct {
	*testTransport
	// dial answers each dial.
	dial func() link.Link
}

// MatchTransportType matches the transport type "test".
func (t *testDialTransport) MatchTransportType(transportType string) bool {
	return transportType == "test"
}

// GetPeerDialer returns no static dialer.
func (t *testDialTransport) GetPeerDialer(context.Context, peer.ID) (*dialer.DialerOpts, error) {
	return nil, nil
}

// DialPeer returns the link of the test's answer.
func (t *testDialTransport) DialPeer(context.Context, peer.ID, string) (link.Link, bool, error) {
	return t.dial(), false, nil
}

// newTestDialController starts a test controller whose transport dials with dial.
func newTestDialController(t *testing.T, dial func() link.Link) (*Controller, *transportHandler) {
	// Replace the transport before anything waits for it.
	t.Helper()
	c, h := newTestController(t)
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		c.tpt = &testDialTransport{testTransport: &testTransport{peerID: c.peerID}, dial: dial}
	})

	// Run the dialers for the length of the test.
	c.linkDialers.SetContext(c.execCtx, true)
	t.Cleanup(c.linkDialers.ClearContext)
	return c, h
}

// TestDialRepeatsAfterEarlyLoss loses a dialed link before the transport
// returns it from the dial, and checks that the request dials another link.
func TestDialRepeatsAfterEarlyLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Mount and lose the first link within its dial.
		remotePeer := newTestPeerID(t)
		first := newTestLink("local-peer", remotePeer)
		second := newTestLink("local-peer", remotePeer)
		second.uuid = 4
		var dials int
		var h *transportHandler
		c, handler := newTestDialController(t, func() link.Link {
			dials++
			if dials > 1 {
				h.HandleLinkEstablished(second)
				return second
			}
			h.HandleLinkEstablished(first)
			h.HandleLinkLost(first)
			return first
		})
		h = handler

		// The request reports the live link and never the lost one.
		lnk, err := c.DialPeerAddr(t.Context(), remotePeer, &dialer.DialerOpts{Address: "addr"})
		if err != nil {
			t.Fatal(err)
		}
		if lnk != link.Link(second) {
			t.Fatalf("dialed link %d, want the live link %d", lnk.GetUUID(), second.uuid)
		}
	})
}

// newTestPeerID generates a valid peer ID.
func newTestPeerID(t *testing.T) peer.ID {
	t.Helper()
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	return p.GetPeerID()
}

// _ is a type assertion
var _ dialer.TransportDialer = (*testDialTransport)(nil)
