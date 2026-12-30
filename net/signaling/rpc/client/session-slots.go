package signaling_rpc_client

import (
	"context"
	"sync"
)

// sessionSlots admits one live session for each remote peer.
//
// The keyed set forgets a peer on its last release, while the session it
// canceled may still be closing. A tracker that renews the demand takes the
// peer's slot, so it waits for that session without delaying other peers.
type sessionSlots struct {
	// mtx guards live.
	mtx sync.Mutex
	// live maps the ID of each peer with a session to a channel that closes when the session ends.
	live map[string]chan struct{}
}

// acquire waits until the peer has no live session and claims its slot.
// It returns the function that frees the slot, or an error once ctx ends.
func (s *sessionSlots) acquire(ctx context.Context, peerID string) (func(), error) {
	for {
		// A session that ends during withdrawal must not start another.
		if ctx.Err() != nil {
			return nil, context.Canceled
		}

		// Claim a free slot.
		s.mtx.Lock()
		ended, taken := s.live[peerID]
		if !taken {
			ended = make(chan struct{})
			if s.live == nil {
				s.live = make(map[string]chan struct{})
			}
			s.live[peerID] = ended
		}
		s.mtx.Unlock()
		if !taken {
			return func() { s.release(peerID, ended) }, nil
		}

		// Wait for the retiring session or for this demand to be withdrawn.
		select {
		case <-ctx.Done():
		case <-ended:
		}
	}
}

// release frees the peer's slot and wakes the trackers that wait for it.
func (s *sessionSlots) release(peerID string, ended chan struct{}) {
	// Free the slot first, so that a woken tracker finds it free.
	s.mtx.Lock()
	delete(s.live, peerID)
	s.mtx.Unlock()
	close(ended)
}
