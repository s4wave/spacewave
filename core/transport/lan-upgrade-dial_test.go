//go:build !js && !tinygo

package transport

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/common/dialrace"
)

// sessionCountingDialer links every dial after a short handshake and counts
// the sessions it opens, as a remote reached at every candidate would.
type sessionCountingDialer struct {
	// sessions counts the dials that completed a handshake.
	sessions atomic.Int32
}

// countedLink stands in for a linked session.
type countedLink struct{ link.Link }

// DialPeerAddr completes a 20 ms handshake. A handshake already in flight
// reaches the remote even if the dialer cancels it, so the session counts.
func (d *sessionCountingDialer) DialPeerAddr(context.Context, peer.ID, string) (link.Link, error) {
	time.Sleep(20 * time.Millisecond)
	d.sessions.Add(1)
	return countedLink{}, nil
}

// TestDialFirstLANCandidateOpensOneSession checks that two candidates that
// both reach the peer open one session. A second session from the same UDP
// socket makes the remote close the older one as superseded.
func TestDialFirstLANCandidateOpensOneSession(t *testing.T) {
	d := &sessionCountingDialer{}
	races := dialrace.NewGroup[peer.ID](dialrace.DefaultStagger)
	remote := peer.ID("\x12\x20" + "remote-peer-remote-peer-remote-p")
	addr, ok := dialFirstLANCandidate(t.Context(), d, races, remote, []string{"192.168.1.20:40001", "10.0.0.20:40001"})
	if !ok || addr == "" {
		t.Fatalf("expected a linked candidate, got %q %v", addr, ok)
	}

	// Let a second dial finish before counting sessions, whether it raced the
	// first or started a stagger later (250 ms plus a 20 ms handshake).
	time.Sleep(400 * time.Millisecond)
	if n := d.sessions.Load(); n != 1 {
		t.Fatalf("two linking candidates opened %d sessions to one peer, want 1", n)
	}
}
