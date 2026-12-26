//go:build !tinygo

package resource_session

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/net/crypto"
	p2ptls "github.com/s4wave/spacewave/net/crypto/tls"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"github.com/sirupsen/logrus"
)

// newTestPairingSession builds a Session with a key and a pairing engine.
func newTestPairingSession(t *testing.T) *nearbyTestSession {
	t.Helper()
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	peerID, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	sess := &nearbyTestSession{key: key, peerID: peerID}
	sess.engine, err = pairing.NewEngine(t.Context(), logrus.NewEntry(logrus.New()), nil, sess, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

// newTestSignalTransport builds a transport for sess that asks no public server
// for addresses.
func newTestSignalTransport(t *testing.T, sess *nearbyTestSession) *s4wave_session.ManualSignalTransport {
	t.Helper()
	identity, err := p2ptls.NewIdentity(sess.key)
	if err != nil {
		t.Fatal(err)
	}
	tpt, err := s4wave_session.NewManualSignalTransport(logrus.NewEntry(logrus.New()), identity, sess.peerID, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tpt.Close() })
	return tpt
}

// newPendingLocalPairing builds a Session resource whose local pairing offer
// waits for an answer, and returns the offer's transport and SDP.
func newPendingLocalPairing(t *testing.T) (*SessionResource, *s4wave_session.ManualSignalTransport, string) {
	t.Helper()
	sess := newTestPairingSession(t)
	tpt := newTestSignalTransport(t, sess)
	offer, err := tpt.CreateOffer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	res := NewSessionResource(logrus.NewEntry(logrus.New()), nil, sess)
	res.replaceLocalPairingTransport(tpt, true)
	return res, tpt, offer
}

// requireTransportClosed fails the test unless tpt was closed. A closed
// transport refuses a wait for its link at once, and an open one waits.
func requireTransportClosed(t *testing.T, tpt *s4wave_session.ManualSignalTransport, remote peer.ID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := tpt.WaitLink(ctx, ctx, remote); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the pairing transport is still open: %v", err)
	}
}

// TestCloseEndsLocalPairingOffer closes a Session whose offer nobody answered.
func TestCloseEndsLocalPairingOffer(t *testing.T) {
	res, tpt, _ := newPendingLocalPairing(t)
	res.Close()
	requireTransportClosed(t, tpt, res.session.GetPeerId())
	if res.localPairing.transport != nil {
		t.Fatal("the closed transport is still pending")
	}
}

// TestFailedLocalPairingLinkClosesTransport ends the wait for a link that never
// comes.
func TestFailedLocalPairingLinkClosesTransport(t *testing.T) {
	res, tpt, _ := newPendingLocalPairing(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	res.waitLocalPairingLink(ctx, tpt, res.session.GetPeerId(), res.session.(*nearbyTestSession).engine, true)
	requireTransportClosed(t, tpt, res.session.GetPeerId())
	if res.localPairing.transport != nil {
		t.Fatal("the closed transport is still pending")
	}
}

// TestCloseKeepsEstablishedPairingLink closes a Session resource after its
// pairing link came up. The pairing goes on, because the engine has the link.
func TestCloseKeepsEstablishedPairingLink(t *testing.T) {
	// Answer the offer from a second client, on this host's own addresses.
	res, tpt, offer := newPendingLocalPairing(t)
	engine := res.session.(*nearbyTestSession).engine
	other := newTestPairingSession(t)
	otherTpt := newTestSignalTransport(t, other)
	answer, err := otherTpt.AcceptOffer(t.Context(), offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := tpt.AcceptAnswer(answer); err != nil {
		t.Fatal(err)
	}

	// Bring the link up on both sides.
	if err := res.startLocalPairingLinkWaiter(other.peerID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	lnk, err := otherTpt.WaitLink(ctx, t.Context(), res.session.GetPeerId())
	if err != nil {
		t.Fatal(err)
	}
	defer lnk.Close()
	errConnected := errors.New("connected")
	if err := engine.Watch(ctx, func(s pairing.Snapshot) error {
		if s.Status == pairing.StatusPeerConnected {
			return errConnected
		}
		return nil
	}); err != errConnected {
		t.Fatalf("the link never came up: %v", err)
	}

	// Close the resource. A canceled link fails the pairing at once.
	res.Close()
	after, cancelAfter := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancelAfter()
	if err := engine.Watch(after, func(s pairing.Snapshot) error {
		if s.Status == pairing.StatusFailed {
			return errors.New(s.ErrMsg)
		}
		return nil
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("closing the resource ended the pairing: %v", err)
	}
}
