package transport_controller

import (
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
)

// lateStreamLink is a link that yields one more accepted stream as it closes.
type lateStreamLink struct {
	*testLink
	// late is the stream accepted while the link closes, nil once accepted.
	late stream.Stream
}

// AcceptStream yields the late stream once the link has closed.
func (l *lateStreamLink) AcceptStream() (stream.Stream, stream.OpenOpts, error) {
	<-l.closed
	if strm := l.late; strm != nil {
		l.late = nil
		return strm, stream.OpenOpts{}, nil
	}
	return nil, stream.OpenOpts{}, io.EOF
}

// countDemand returns how many EstablishLinkWithPeer directives are live.
func countDemand(c *Controller) int {
	var count int
	for _, di := range c.bus.GetDirectives() {
		if _, ok := di.GetDirective().(link.EstablishLinkWithPeer); ok {
			count++
		}
	}
	return count
}

// TestLateStreamLeavesClosedDemand loses the only link to a peer while the
// link still delivers a stream, and checks that the stream asks for no new
// link to that peer.
func TestLateStreamLeavesClosedDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Mount a link that nobody holds.
		c, h := newTestController(t)
		strm := newBlockingMountedStream(protocol.ID("test/late"))
		lnk := &lateStreamLink{testLink: newTestLink(c.peerID, peer.ID("remote-peer")), late: strm}
		h.HandleLinkEstablished(lnk)
		synctest.Wait()
		if got := countDemand(c); got != 1 {
			t.Fatalf("%d live link demands with a mounted link, want 1", got)
		}

		// Lose the link, whose accept loop then yields the late stream.
		h.HandleLinkLost(lnk)
		synctest.Wait()

		// The demand ended with the link, and the stream is closed.
		if got := countDemand(c); got != 0 {
			t.Fatalf("%d live link demands after the link closed, want 0", got)
		}
		select {
		case <-strm.closed:
		default:
			t.Fatal("late stream stayed open")
		}
	})
}

// TestLinkClosesWithItsDemand checks that the link closes, and leaves the
// index, once its unreferenced demand has expired, and not before.
func TestLinkClosesWithItsDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Mount a link while a caller holds its peer.
		c, h := newTestController(t)
		lnk := newTestLink(c.peerID, peer.ID("remote-peer"))
		_, ref, err := c.bus.AddDirective(t.Context(), link.NewEstablishLinkWithPeer(lnk.localPeer, lnk.remotePeer), nil)
		if err != nil {
			t.Fatal(err)
		}
		h.HandleLinkEstablished(lnk)

		// Held demand keeps the link open.
		time.Sleep(time.Hour)
		if linkClosed(lnk) {
			t.Fatal("held link closed")
		}

		// Released demand closes it after the hold-open.
		ref.Release()
		time.Sleep(time.Minute)
		synctest.Wait()
		if !linkClosed(lnk) {
			t.Fatal("link outlived its demand")
		}
		if links := c.GetPeerLinks(lnk.remotePeer); len(links) != 0 {
			t.Fatalf("%d links indexed after the demand ended", len(links))
		}
	})
}

// linkClosed reports whether the test link has closed.
func linkClosed(lnk *testLink) bool {
	select {
	case <-lnk.closed:
		return true
	default:
		return false
	}
}

// _ is a type assertion
var _ link.Link = (*lateStreamLink)(nil)
