package signaling_rpc_client

import (
	"context"
	"io"
	"sync"

	signaling_rpc "github.com/s4wave/spacewave/net/signaling/rpc"
)

// fakeSignaling is a signaling service that records the sessions of each peer.
type fakeSignaling struct {
	signaling_rpc.SRPCSignalingClient
	// closeDelay runs while a session closes, if set.
	closeDelay func(peerID string)
	// lateOpen makes a session deliver one more opening after it closed.
	lateOpen bool

	// mtx guards the fields below.
	mtx sync.Mutex
	// opened counts the sessions opened for each peer.
	opened map[string]int
	// live counts the sessions of each peer that have not finished closing.
	live map[string]int
	// overlapped is whether a peer ever had two live sessions.
	overlapped bool
	// sessions holds the newest session of each peer.
	sessions map[string]*fakeSession
}

// newFakeSignaling constructs a service without sessions.
func newFakeSignaling() *fakeSignaling {
	return &fakeSignaling{
		opened:   make(map[string]int),
		live:     make(map[string]int),
		sessions: make(map[string]*fakeSession),
	}
}

// Session opens a session, whose peer the init message names.
func (s *fakeSignaling) Session(ctx context.Context) (signaling_rpc.SRPCSignaling_SessionClient, error) {
	return &fakeSession{
		srv:    s,
		ctx:    ctx,
		inited: make(chan struct{}),
		broken: make(chan struct{}),
		closed: make(chan struct{}),
	}, nil
}

// counts returns how often a peer's session opened and how many are live.
func (s *fakeSignaling) counts(peerID string) (opened, live int) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.opened[peerID], s.live[peerID]
}

// breakSession ends the newest session of a peer from the server side.
func (s *fakeSignaling) breakSession(peerID string) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	close(s.sessions[peerID].broken)
}

// fakeSession is the client's end of one session.
type fakeSession struct {
	signaling_rpc.SRPCSignaling_SessionClient
	srv *fakeSignaling
	ctx context.Context
	// peerID is set before inited closes.
	peerID string
	// inited is closed by the init message.
	inited chan struct{}
	// broken is closed when the server ends the session.
	broken chan struct{}
	// closed is closed when the client starts to close the session.
	closed chan struct{}
	// received counts the calls to Recv.
	received int
}

// Send registers the session under the peer of its init message.
func (s *fakeSession) Send(req *signaling_rpc.SessionRequest) error {
	// Only the init message names a peer.
	init := req.GetInit()
	if init == nil {
		return nil
	}

	// Count the session and compare it with the peer's others.
	s.srv.mtx.Lock()
	defer s.srv.mtx.Unlock()
	s.peerID = init.GetPeerId()
	s.srv.opened[s.peerID]++
	s.srv.live[s.peerID]++
	s.srv.overlapped = s.srv.overlapped || s.srv.live[s.peerID] > 1
	s.srv.sessions[s.peerID] = s

	// Let the receiver open the session.
	close(s.inited)
	return nil
}

// Recv opens the session and then waits for either side to end it.
func (s *fakeSession) Recv() (*signaling_rpc.SessionResponse, error) {
	// Open the session as soon as the peer is known.
	s.received++
	if s.received == 1 {
		<-s.inited
		return openedResponse(1), nil
	}

	// Deliver what was in flight when the client closed, then the end.
	select {
	case <-s.broken:
		return nil, io.ErrUnexpectedEOF
	case <-s.closed:
	}
	if s.srv.lateOpen && s.received == 2 {
		return openedResponse(2), nil
	}
	return nil, context.Canceled
}

// Close ends the session, which stays live until the delay has passed.
func (s *fakeSession) Close() error {
	// Release the receiver before the delay.
	close(s.closed)
	if s.srv.closeDelay != nil {
		s.srv.closeDelay(s.peerID)
	}

	// The session has ended.
	s.srv.mtx.Lock()
	s.srv.live[s.peerID]--
	s.srv.mtx.Unlock()
	return nil
}

// openedResponse announces a session generation.
func openedResponse(seqno uint64) *signaling_rpc.SessionResponse {
	return &signaling_rpc.SessionResponse{Body: &signaling_rpc.SessionResponse_Opened{Opened: seqno}}
}

// _ is a type assertion
var _ signaling_rpc.SRPCSignaling_SessionClient = (*fakeSession)(nil)
