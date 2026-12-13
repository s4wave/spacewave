package dialrace

import "context"

// Ticket is one dial admitted to a race. The holder dials with Context and
// reports the outcome with Done exactly once.
type Ticket[K comparable] struct {
	// g is the Group that admitted the dial.
	g *Group[K]
	// key is the remote being dialed.
	key K
	// r is the race the dial joined.
	r *race
	// ctx ends when the caller's context ends or another dial links the key.
	ctx context.Context
	// release cancels ctx and detaches it from the race.
	release func()
}

// newTicket builds the ticket for one admitted dial, scoping its context to
// both the caller and the race.
func (g *Group[K]) newTicket(ctx context.Context, key K, r *race) *Ticket[K] {
	tctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.ctx, cancel)
	return &Ticket[K]{g: g, key: key, r: r, ctx: tctx, release: func() {
		stop()
		cancel()
	}}
}

// Context returns the context to dial with. It ends when the caller's
// context ends or another dial in the race links the key.
func (t *Ticket[K]) Context() context.Context {
	return t.ctx
}

// Done ends the dial, recording whether it linked the key. A linking dial
// cancels the rest of the race; the race is dropped after its last dial.
func (t *Ticket[K]) Done(linked bool) {
	// Detach the dial's context from the race.
	t.release()

	// Count the dial out and record a link under the group lock.
	g, r := t.g, t.r
	g.mtx.Lock()
	defer g.mtx.Unlock()
	r.active--
	if linked && !r.linked {
		r.linked = true
		r.cancel()
	}

	// Wake joiners waiting on the stagger, and drop the finished race.
	close(r.ended)
	r.ended = make(chan struct{})
	if r.active == 0 {
		r.cancel()
		if g.races[t.key] == r {
			delete(g.races, t.key)
		}
	}
}
