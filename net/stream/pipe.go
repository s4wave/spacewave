package stream

import (
	"io"
	"net"
	"sync"
	"time"

	"github.com/pion/transport/v5/deadline"
)

// NewPipe returns the two connected ends of an in-memory Stream. Each
// direction holds up to window unread bytes, so a Write returns once its bytes
// fit, as a Write on a link's stream returns once its flow-control window
// takes them. Close on either end lets the peer read what was written before
// it, then returns io.EOF to the peer's Read and io.ErrClosedPipe to its Write.
func NewPipe(window int) (Stream, Stream) {
	p := &pipe{window: window, wake: make(chan struct{})}
	return p.end(0), p.end(1)
}

// pipe is the state both ends of a pipe share.
type pipe struct {
	// window bounds the unread bytes of each direction.
	window int

	// mu guards the fields below.
	mu sync.Mutex
	// unread holds, at index i, the bytes written to end i and not yet read.
	unread [2][]byte
	// closed is set, at index i, once end i closes.
	closed [2]bool
	// wake is closed and replaced on each change to the fields above.
	wake chan struct{}
}

// end constructs end i of the pipe.
func (p *pipe) end(i int) *pipeEnd {
	return &pipeEnd{p: p, i: i, rd: deadline.New(), wd: deadline.New()}
}

// changed wakes every pending Read and Write. The caller holds mu.
func (p *pipe) changed() {
	close(p.wake)
	p.wake = make(chan struct{})
}

// pipeEnd is one end of a pipe. It reads unread[i] and writes unread[1-i].
type pipeEnd struct {
	// p is the shared pipe.
	p *pipe
	// i is this end's index.
	i int
	// rd is the read deadline.
	rd *deadline.Deadline
	// wd is the write deadline.
	wd *deadline.Deadline
}

// Read reads the bytes written to this end, waiting for at least one.
func (e *pipeEnd) Read(b []byte) (int, error) {
	p, i := e.p, e.i
	for {
		if err := e.rd.Err(); err != nil {
			return 0, err
		}
		p.mu.Lock()
		switch {
		case p.closed[i]:
			p.mu.Unlock()
			return 0, net.ErrClosed
		case len(p.unread[i]) != 0:
			n := copy(b, p.unread[i])
			p.unread[i] = p.unread[i][n:]
			p.changed()
			p.mu.Unlock()
			return n, nil
		case p.closed[1-i]:
			p.mu.Unlock()
			return 0, io.EOF
		}
		wake := p.wake
		p.mu.Unlock()

		select {
		case <-wake:
		case <-e.rd.Done():
		}
	}
}

// Write writes b to the peer, waiting while the peer's unread bytes fill the
// window.
func (e *pipeEnd) Write(b []byte) (int, error) {
	p, i := e.p, e.i
	var n int
	for {
		if err := e.wd.Err(); err != nil {
			return n, err
		}
		p.mu.Lock()
		switch {
		case p.closed[i]:
			p.mu.Unlock()
			return n, net.ErrClosed
		case p.closed[1-i]:
			p.mu.Unlock()
			return n, io.ErrClosedPipe
		}
		if room := p.window - len(p.unread[1-i]); room > 0 {
			k := min(room, len(b)-n)
			p.unread[1-i] = append(p.unread[1-i], b[n:n+k]...)
			n += k
			p.changed()
		}
		if n == len(b) {
			p.mu.Unlock()
			return n, nil
		}
		wake := p.wake
		p.mu.Unlock()

		select {
		case <-wake:
		case <-e.wd.Done():
		}
	}
}

// SetReadDeadline sets the deadline of pending and future Reads.
func (e *pipeEnd) SetReadDeadline(t time.Time) error {
	e.rd.Set(t)
	return nil
}

// SetWriteDeadline sets the deadline of pending and future Writes.
func (e *pipeEnd) SetWriteDeadline(t time.Time) error {
	e.wd.Set(t)
	return nil
}

// SetDeadline sets both deadlines.
func (e *pipeEnd) SetDeadline(t time.Time) error {
	e.rd.Set(t)
	e.wd.Set(t)
	return nil
}

// Close closes this end and drops the bytes it has not read.
func (e *pipeEnd) Close() error {
	// Mark the end closed once, and wake both ends' pending calls.
	p := e.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed[e.i] {
		p.closed[e.i] = true
		p.unread[e.i] = nil
		p.changed()
	}
	return nil
}

// _ is a type assertion
var _ Stream = (*pipeEnd)(nil)
