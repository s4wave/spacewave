package resource_proxy

import "context"

// Pace caps how many watches the proxies sharing it open again at the same
// time. When an upstream that carries thousands of clients is replaced, their
// watches all reopen at once, and a call a person waits for would share the CPU
// with them. The proxy's other calls and its bindings take no turn, so they go
// ahead of the watches.
//
// A turn covers the exchange that opens the watch's route. It does not last
// until the watch answers, because a watch with nothing to show never does. So
// the pace limits how fast watches reach the upstream, and not how many the
// upstream computes at once. The turns go in the order the watches asked, and
// not client by client, which made every client's calls slower.
type Pace struct {
	// turns holds one value for each watch being opened.
	turns chan struct{}
}

// NewPace constructs a pace of at most max watches opened at the same time.
func NewPace(max int) *Pace {
	return &Pace{turns: make(chan struct{}, max)}
}

// take waits for a turn, and returns ctx's error when ctx ends first. A caller
// that got a turn gives it back with put.
func (p *Pace) take(ctx context.Context) error {
	select {
	case p.turns <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// put gives a turn back.
func (p *Pace) put() {
	<-p.turns
}
