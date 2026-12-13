// Package dialrace staggers concurrent dials to one remote's addresses and
// stops the race once one dial links the remote.
//
// Racing every address of a peer at once can link it twice when two addresses
// reach the same host. The remote then sees both sessions arrive from the
// dialer's one UDP socket and closes the older as superseded, dropping a link
// the dialer already reported. A Group admits dials to one key dialStagger
// apart, as in Happy Eyeballs (RFC 8305): a reachable address behind an
// unreachable one waits the stagger instead of a full handshake timeout, and
// two reachable addresses rarely both link.
package dialrace

import (
	"context"
	"sync"
	"time"
)

// DefaultStagger is how long one dial to a remote runs before a dial to
// another of its addresses may start.
const DefaultStagger = 250 * time.Millisecond

// Group runs one staggered dial race per key. Every caller that dials a
// remote over the same local socket shares one Group so their dials stagger
// against each other.
type Group[K comparable] struct {
	// stagger is the minimum gap between dial starts for one key.
	stagger time.Duration
	// mtx guards races and every race's fields.
	mtx sync.Mutex
	// races holds the race for each key with a dial in flight. A race is
	// removed when its last dial ends.
	races map[K]*race
}

// race is the staggered dial race to one key. Fields are guarded by the
// Group's mtx.
type race struct {
	// ctx ends every dial in the race; cancel runs once one dial links or
	// the last dial ends.
	ctx    context.Context
	cancel context.CancelFunc
	// linked reports a dial in the race linked the remote.
	linked bool
	// active counts the dials in flight.
	active int
	// lastStart is when the newest dial started.
	lastStart time.Time
	// ended closes when a dial ends, then is replaced.
	ended chan struct{}
}

// NewGroup builds a Group that starts dials to one key stagger apart.
func NewGroup[K comparable](stagger time.Duration) *Group[K] {
	return &Group[K]{stagger: stagger, races: make(map[K]*race)}
}

// Join waits until key has no dial in flight, its newest dial has run the
// stagger, or a dial ends unlinked, then admits one dial. It returns a nil
// Ticket when ctx ends first or when a dial in the race links the key; linked
// reports the latter. A race that linked may already be gone from the map
// and its link not yet indexed by the transport, so Join checks the race it
// waited on.
func (g *Group[K]) Join(ctx context.Context, key K) (tk *Ticket[K], linked bool) {
	for {
		g.mtx.Lock()
		r := g.races[key]
		if r == nil {
			rctx, cancel := context.WithCancel(context.Background())
			r = &race{ctx: rctx, cancel: cancel, ended: make(chan struct{})}
			g.races[key] = r
		}
		if r.linked {
			g.mtx.Unlock()
			return nil, true
		}
		wait := g.stagger - time.Since(r.lastStart)
		if r.active == 0 || wait <= 0 {
			r.active++
			r.lastStart = time.Now()
			g.mtx.Unlock()
			return g.newTicket(ctx, key, r), false
		}
		ended := r.ended
		g.mtx.Unlock()

		//gostyle:timer deadline
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false
		case <-ended:
		case <-timer.C:
		}
		timer.Stop()

		// Stop when the race waited on linked the key.
		g.mtx.Lock()
		raceLinked := r.linked
		g.mtx.Unlock()
		if raceLinked {
			return nil, true
		}
	}
}
