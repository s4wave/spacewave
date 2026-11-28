package webrtc

import (
	"errors"
	"io"
	"testing"

	pion_webrtc "github.com/pion/webrtc/v4"
	"github.com/quic-go/quic-go"
	"github.com/sirupsen/logrus"
)

func TestCreateDataChannelRegistersNegotiationCallbackFirst(t *testing.T) {
	// Construct an answerer session for negotiated data channel creation.
	tpt := &WebRTC{
		conf: &Config{},
		le:   logrus.NewEntry(logrus.New()),
	}
	tkr := &sessionTracker{
		w:       tpt,
		le:      tpt.le,
		offerer: false,
	}
	pc, err := pion_webrtc.NewPeerConnection(pion_webrtc.Configuration{})
	if err != nil {
		t.Fatal(err.Error())
	}
	defer func() { _ = pc.Close() }()
	sess := &session{t: tkr, pc: pc}

	// Create the channel while checking negotiation callback registration order.
	var onNegotiationNeeded func()
	_, err = sess.createDataChannel(
		func(cb func()) {
			onNegotiationNeeded = cb
		},
		func(string, *pion_webrtc.DataChannelInit) (*pion_webrtc.DataChannel, error) {
			if onNegotiationNeeded == nil {
				t.Fatal("data channel created before negotiation callback registration")
			}
			onNegotiationNeeded()
			return nil, nil
		},
	)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify channel creation advanced the session negotiation sequence.
	var localSeqno uint64
	sess.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		localSeqno = sess.localSeqno
	})
	if localSeqno != 1 {
		t.Fatalf("local sequence %d, want 1", localSeqno)
	}

	// Transmit and verify the initial offer request for the session sequence.
	var signals []*WebRtcSignal
	xmit := func(sig *WebRtcSignal) {
		signals = append(signals, sig)
	}
	lastLocalSeqno, transmitted, err := tkr.transmitLocalNegotiation(
		sess,
		tkr.le,
		localSeqno,
		0,
		xmit,
	)
	if err != nil {
		t.Fatal(err.Error())
	}
	if !transmitted {
		t.Fatal("initial request_offer was not transmitted")
	}
	if lastLocalSeqno != 1 {
		t.Fatalf("last local sequence %d, want 1", lastLocalSeqno)
	}

	// Recheck the same sequence and verify no offer request is repeated.
	lastLocalSeqno, transmitted, err = tkr.transmitLocalNegotiation(
		sess,
		tkr.le,
		localSeqno,
		lastLocalSeqno,
		xmit,
	)
	if err != nil {
		t.Fatal(err.Error())
	}
	if transmitted {
		t.Fatal("unchanged local sequence retransmitted request_offer")
	}
	if lastLocalSeqno != 1 {
		t.Fatalf("last local sequence %d after recheck, want 1", lastLocalSeqno)
	}
	if len(signals) != 1 {
		t.Fatalf("request_offer count %d, want 1", len(signals))
	}
	if signals[0].GetRequestOffer() != 1 {
		t.Fatalf("request_offer sequence %d, want 1", signals[0].GetRequestOffer())
	}
}

func TestRemoteICECandidateApplierStopsAtCompletion(t *testing.T) {
	// Construct a candidate sequence containing an end-of-candidates marker.
	mlineIndex := uint16(0)
	candidates := []pion_webrtc.ICECandidateInit{
		{Candidate: "candidate:1 1 udp 2130706431 192.0.2.1 5000 typ host"},
		{SDPMLineIndex: &mlineIndex},
		{Candidate: "candidate:2 1 udp 2130706431 192.0.2.2 5001 typ host"},
	}
	var applied []pion_webrtc.ICECandidateInit
	applier := remoteICECandidateApplier{add: func(candidate pion_webrtc.ICECandidateInit) error {
		applied = append(applied, candidate)
		return nil
	}}

	// Apply the candidate sequence and verify processing stops at completion.
	err := applier.apply(candidates)
	if err != nil {
		t.Fatal(err.Error())
	}
	if len(applied) != 2 {
		t.Fatalf("applied candidate count %d, want 2", len(applied))
	}
	if applied[0].Candidate == "" {
		t.Fatal("end-of-candidates applied before the candidate")
	}
	if applied[1].Candidate != "" {
		t.Fatal("final application was not end-of-candidates")
	}
}

func TestRemoteICECandidateApplierPropagatesFailure(t *testing.T) {
	// Construct a candidate applier that rejects the completion marker.
	wantErr := errors.New("candidate rejected")
	candidates := []pion_webrtc.ICECandidateInit{
		{Candidate: "candidate:1 1 udp 2130706431 192.0.2.1 5000 typ host"},
		{},
		{Candidate: "candidate:2 1 udp 2130706431 192.0.2.2 5001 typ host"},
	}
	var calls int
	applier := remoteICECandidateApplier{add: func(candidate pion_webrtc.ICECandidateInit) error {
		calls++
		if candidate.Candidate == "" {
			return wantErr
		}
		return nil
	}}
	err := applier.apply(candidates)
	if !errors.Is(err, wantErr) {
		t.Fatalf("error %v, want %v", err, wantErr)
	}
	if calls != 2 {
		t.Fatalf("AddICECandidate calls %d, want 2", calls)
	}
}

// TestLinkCloseCauseRearmsAfterPathLoss checks that a QUIC idle timeout or
// stateless reset leaves the presence epoch for the next dial. The peer that
// saw the timeout is the only one that can tell: the other sees its data
// channel close as if the link were closed on purpose, and spends the epoch.
// If the timed-out side spent it too, neither would dial again.
func TestLinkCloseCauseRearmsAfterPathLoss(t *testing.T) {
	for _, tc := range []struct {
		name    string
		connErr error
		want    error
	}{
		{"connection up", nil, errLinkClosedLocally},
		{"idle timeout", &quic.IdleTimeoutError{}, errLinkPathLost},
		{"stateless reset", &quic.StatelessResetError{}, errLinkPathLost},
		{"remote close", &quic.ApplicationError{Remote: true}, io.EOF},
	} {
		if got := linkCloseCause(tc.connErr); !errors.Is(got, tc.want) {
			t.Errorf("%s: linkCloseCause = %v, want %v", tc.name, got, tc.want)
		}
	}
}
