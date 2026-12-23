package webrtc

import (
	"context"
	"testing"

	pion_webrtc "github.com/pion/webrtc/v4"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/signaling"
	"github.com/sirupsen/logrus"
)

// presenceTestSignal is a signaling session that accepts every signal and
// reports presence through the tracker state the test sets directly.
type presenceTestSignal struct {
	local, remote peer.ID
}

// GetLocalPeerID returns the local peer ID.
func (s *presenceTestSignal) GetLocalPeerID() peer.ID { return s.local }

// GetRemotePeerID returns the remote peer ID.
func (s *presenceTestSignal) GetRemotePeerID() peer.ID { return s.remote }

// Send accepts the signal.
func (s *presenceTestSignal) Send(context.Context, []byte) error { return nil }

// Recv blocks until ctx ends.
func (s *presenceTestSignal) Recv(ctx context.Context) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// GetPresence reports a fixed epoch that never changes.
func (s *presenceTestSignal) GetPresence() (uint64, <-chan struct{}) { return 1, nil }

// newPresenceTestTracker builds an offerer session tracker whose remote peer
// is present at epoch 1 on one signaling session.
func newPresenceTestTracker(t *testing.T) (*sessionTracker, *attachedSignal) {
	// Generate the local and remote identities.
	local, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	remotePub, err := remote.GetPeerID().ExtractPublicKey()
	if err != nil {
		t.Fatal(err)
	}

	// Build a transport whose PeerConnections use the static configuration.
	le := logrus.NewEntry(logrus.New())
	w := &WebRTC{
		le:         le,
		conf:       &Config{},
		peerID:     local.GetPeerID(),
		webrtcApi:  pion_webrtc.NewAPI(),
		webrtcConf: &pion_webrtc.Configuration{},
	}

	// Attach one signaling session reporting the remote peer at epoch 1.
	sig := &attachedSignal{
		session: &presenceTestSignal{local: local.GetPeerID(), remote: remote.GetPeerID()},
		cancel:  func() {},
		epoch:   1,
	}
	return &sessionTracker{
		w:        w,
		le:       le,
		peerID:   remote.GetPeerID(),
		peerPub:  remotePub,
		offerer:  true,
		rxSignal: make(chan *WebRtcSignal),
		signals:  []*attachedSignal{sig},
	}, sig
}

// rejoin publishes a new presence epoch for the remote peer.
func rejoin(s *sessionTracker, sig *attachedSignal) {
	s.w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		sig.epoch++
		broadcast()
	})
}

// TestPresenceChangeKeepsOfferRequest verifies that an offerer session ending
// on a presence change hands the next session the offer request it owes. The
// answerer asks once per negotiation and waits without a timeout, so a
// dropped request would leave both peers waiting until the next rejoin.
func TestPresenceChangeKeepsOfferRequest(t *testing.T) {
	// The opening request was never read: presence changed while the session
	// was being constructed.
	t.Run("unread", func(t *testing.T) {
		// Start the session after the remote peer rejoined.
		s, sig := newPresenceTestTracker(t)
		pres, _, _ := s.snapshot()
		rejoin(s, sig)
		req := &WebRtcSignal{Body: &WebRtcSignal_RequestOffer{RequestOffer: 1}}

		// The session ends at once and hands the request on.
		rearm, next, err := s.runSession(t.Context(), pres, req)
		if err == nil || rearm || next != req {
			t.Fatalf("runSession = (%v, %v, %v), want the unread request", rearm, next, err)
		}
	})

	// The session read the request before any answer landed.
	t.Run("read", func(t *testing.T) {
		// Run the session at the current presence.
		s, sig := newPresenceTestTracker(t)
		pres, _, _ := s.snapshot()
		type result struct {
			rearm bool
			next  *WebRtcSignal
			err   error
		}
		done := make(chan result, 1)
		go func() {
			rearm, next, err := s.runSession(t.Context(), pres, nil)
			done <- result{rearm, next, err}
		}()

		// Deliver the request, then publish the rejoin it raced with.
		req := &WebRtcSignal{Body: &WebRtcSignal_RequestOffer{RequestOffer: 1}}
		s.rxSignal <- req
		rejoin(s, sig)

		// The session ends on the presence change and hands the request on.
		res := <-done
		if res.err == nil || res.rearm || res.next != req {
			t.Fatalf("runSession = (%v, %v, %v), want the read request", res.rearm, res.next, res.err)
		}
	})
}

// TestPresenceChangeKeepsUnansweredOffer verifies that an answerer session
// ending on a presence change hands the next session the offer whose answer
// still waits for the key of the remote peer. The offerer sends an offer once
// and would otherwise wait until the next rejoin.
func TestPresenceChangeKeepsUnansweredOffer(t *testing.T) {
	// Run an answerer session that does not know the remote key.
	s, sig := newPresenceTestTracker(t)
	s.offerer, s.peerPub = false, nil
	pres, _, _ := s.snapshot()
	var next *WebRtcSignal
	done := make(chan error, 1)
	go func() {
		var err error
		_, next, err = s.runSession(t.Context(), pres, nil)
		done <- err
	}()

	// Deliver an offer, then publish the rejoin it raced with.
	_, desc := newLocalOffer(t)
	offer := &WebRtcSignal{Body: &WebRtcSignal_Sdp{Sdp: &WebRtcSdp{
		TxSeqno: 1,
		SdpType: "offer",
		Sdp:     desc.SDP,
		OfferId: offerDigest(desc.SDP),
	}}}
	s.rxSignal <- offer
	rejoin(s, sig)

	// The session ends on the presence change and hands the offer on.
	if err := <-done; err == nil || next != offer {
		t.Fatalf("runSession = (%v, %v), want the unanswered offer", next, err)
	}
}

var _ signaling.SignalPeerSession = (*presenceTestSignal)(nil)
