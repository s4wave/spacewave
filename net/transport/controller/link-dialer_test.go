package transport_controller

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/tptaddr"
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

// TestDialTptAddrReconnects holds an address dial request through the loss of
// its link, and checks that it offers the next link and only while that lives.
func TestDialTptAddrReconnects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Answer each dial with a new mounted link.
		remotePeer := newTestPeerID(t)
		var dialed []*testLink
		var h *transportHandler
		c, handler := newTestDialController(t, func() link.Link {
			lnk := newTestLink("local-peer", remotePeer)
			lnk.uuid = uint64(len(dialed) + 10)
			dialed = append(dialed, lnk)
			h.HandleLinkEstablished(lnk)
			return lnk
		})
		h = handler
		rel, err := c.bus.AddController(t.Context(), c, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer rel()

		// Hold the peer, and request the address while recording its links.
		_, demand, err := c.bus.AddDirective(t.Context(), link.NewEstablishLinkWithPeer("local-peer", remotePeer), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer demand.Release()
		var offered []link.Link
		opts := &dialer.DialerOpts{Address: "test|addr"}
		_, ref, err := c.bus.AddDirective(
			t.Context(),
			tptaddr.NewDialTptAddr(opts, "local-peer", remotePeer),
			directive.NewTypedCallbackHandler[tptaddr.DialTptAddrValue](
				func(v directive.TypedAttachedValue[tptaddr.DialTptAddrValue]) {
					offered = append(offered, v.GetValue())
				},
				func(v directive.TypedAttachedValue[tptaddr.DialTptAddrValue]) {
					offered = slices.DeleteFunc(offered, func(lnk link.Link) bool { return lnk == v.GetValue() })
				}, nil, nil,
			),
		)
		if err != nil {
			t.Fatal(err)
		}
		check := func(want int) {
			t.Helper()
			synctest.Wait()
			if len(dialed) != want || len(offered) != 1 || offered[0] != link.Link(dialed[want-1]) {
				t.Fatalf("dialed %d links and offered %v, want only link %d", len(dialed), offered, want)
			}
		}
		check(1)

		// Each loss replaces the offered link with a new one.
		for want := 2; want < 5; want++ {
			h.HandleLinkLost(dialed[want-2])
			check(want)
		}

		// A released request dials no more.
		ref.Release()
		synctest.Wait()
		h.HandleLinkLost(dialed[3])
		time.Sleep(time.Hour)
		if len(dialed) != 4 {
			t.Fatalf("released request dialed %d links, want 4", len(dialed))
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
