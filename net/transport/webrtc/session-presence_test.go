package webrtc

import (
	"context"
	"errors"
	"testing"
	"time"

	pion_webrtc "github.com/pion/webrtc/v4"
	"github.com/s4wave/spacewave/net/crypto"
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

// answerTestSignal is a signaling session that opens each signal sent to the
// remote peer, or refuses it when err is set.
type answerTestSignal struct {
	presenceTestSignal
	// priv is the key of the remote peer.
	priv crypto.PrivKey
	// err refuses every signal when set.
	err error
	// sent receives the accepted signals.
	sent chan *WebRtcSignal
}

// Send opens the signal and hands it to the test.
func (s *answerTestSignal) Send(ctx context.Context, msg []byte) error {
	// Refuse or open the signal.
	if s.err != nil {
		return s.err
	}
	sig, err := DecodeWebRtcSignal(msg, s.priv)
	if err != nil {
		return err
	}

	// Hand it to the test.
	select {
	case s.sent <- sig:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitAnswerSent waits until the session that sends over s sent an answer and
// recorded that it did. It sends its next signal only then.
func (s *answerTestSignal) waitAnswerSent(t *testing.T) {
	t.Helper()
	var answered bool
	for {
		select {
		case <-t.Context().Done():
			t.Fatal("the session sent no answer")
		case sig := <-s.sent:
			if answered {
				return
			}
			answered = sig.GetSdp().GetSdpType() == "answer"
		}
	}
}

// answerTest is an answerer session that opened from an offer.
type answerTest struct {
	// s is the tracker, whose remote peer is present on sig.
	s   *sessionTracker
	sig *attachedSignal
	// remote is the signaling session of sig.
	remote *answerTestSignal
	// offer is the signal that opened the session.
	offer *WebRtcSignal
	// done receives the outcome of the session.
	done chan answerTestResult
}

// answerTestResult is what runSession returned.
type answerTestResult struct {
	rearm bool
	next  *WebRtcSignal
	err   error
}

// newAnswerTest builds an answerer tracker and an offer for it. The tracker
// knows the key of its remote peer.
func newAnswerTest(t *testing.T) *answerTest {
	// Give the remote peer a key the test holds.
	t.Helper()
	s, sig := newPresenceTestTracker(t)
	priv, id := newEmbeddedKey(t)
	remote := &answerTestSignal{priv: priv, sent: make(chan *WebRtcSignal)}
	s.offerer, s.peerID, s.peerPub, sig.session = false, id, priv.GetPublic(), remote

	// Create the offer on a separate connection.
	_, desc := newLocalOffer(t)
	offer := &WebRtcSignal{Body: &WebRtcSignal_Sdp{Sdp: &WebRtcSdp{
		TxSeqno: 1,
		SdpType: "offer",
		Sdp:     desc.SDP,
		OfferId: offerDigest(desc.SDP),
	}}}
	return &answerTest{s: s, sig: sig, remote: remote, offer: offer, done: make(chan answerTestResult, 1)}
}

// failICE makes the PeerConnections of the tracker fail within a second.
func (a *answerTest) failICE() {
	var engine pion_webrtc.SettingEngine
	engine.SetICETimeouts(200*time.Millisecond, 400*time.Millisecond, 100*time.Millisecond)
	a.s.w.webrtcApi = pion_webrtc.NewAPI(pion_webrtc.WithSettingEngine(engine))
}

// start runs the session, opened by first.
func (a *answerTest) start(t *testing.T, first *WebRtcSignal) {
	pres, _, _ := a.s.snapshot()
	go func() {
		rearm, next, err := a.s.runSession(t.Context(), pres, first)
		a.done <- answerTestResult{rearm, next, err}
	}()
}

// require waits for the session to end with an error, and checks whether it may
// run again in its epoch and which signal it handed on.
func (a *answerTest) require(t *testing.T, rearm bool, next *WebRtcSignal) error {
	t.Helper()
	res := <-a.done
	if res.err == nil || res.rearm != rearm || res.next != next {
		t.Fatalf("runSession = (%v, %v, %v), want (%v, %v) and an error", res.rearm, res.next, res.err, rearm, next)
	}
	return res.err
}

// TestPresenceChangeKeepsUnansweredOffer verifies that an answerer session
// ending on a presence change hands the next session the offer only while its
// answer is unsent. The offerer sends an offer once and would otherwise wait
// until the next rejoin.
func TestPresenceChangeKeepsUnansweredOffer(t *testing.T) {
	// The answer still waits for the key of the remote peer.
	t.Run("unsent", func(t *testing.T) {
		a := newAnswerTest(t)
		a.s.peerPub = nil
		a.start(t, nil)
		a.s.rxSignal <- a.offer
		rejoin(a.s, a.sig)
		_ = a.require(t, false, a.offer)
	})

	// The remote peer has the answer.
	t.Run("sent", func(t *testing.T) {
		a := newAnswerTest(t)
		a.start(t, a.offer)
		a.remote.waitAnswerSent(t)
		rejoin(a.s, a.sig)
		_ = a.require(t, false, nil)
	})
}

// TestFailureKeepsUnansweredOffer verifies that an answerer session that fails
// before it sent its answer hands the offer to the next session in the same
// presence epoch.
func TestFailureKeepsUnansweredOffer(t *testing.T) {
	// ICE fails while the answer waits for the key of the remote peer.
	t.Run("ice unsent", func(t *testing.T) {
		a := newAnswerTest(t)
		a.failICE()
		a.s.peerPub = nil
		a.start(t, a.offer)
		_ = a.require(t, true, a.offer)
	})

	// ICE fails after the remote peer got the answer.
	t.Run("ice sent", func(t *testing.T) {
		a := newAnswerTest(t)
		a.failICE()
		a.start(t, a.offer)
		a.remote.waitAnswerSent(t)
		go func() {
			for {
				select {
				case <-t.Context().Done():
					return
				case <-a.remote.sent:
				}
			}
		}()
		_ = a.require(t, true, nil)
	})

	// The answer could not be sent, so the next session starts after a pause.
	t.Run("send", func(t *testing.T) {
		a := newAnswerTest(t)
		a.remote.err = errors.New("send refused")
		a.start(t, a.offer)
		var retryErr *retryError
		if err := a.require(t, true, a.offer); !errors.As(err, &retryErr) {
			t.Fatalf("the session ended with %v, want a retryError", err)
		}
	})
}

var (
	_ signaling.SignalPeerSession = (*presenceTestSignal)(nil)
	_ signaling.SignalPeerSession = (*answerTestSignal)(nil)
)
