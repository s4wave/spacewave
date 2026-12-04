package websocket

import (
	"context"
	"io"
	"net"
	"sync/atomic"
	"time"

	websocket "github.com/aperturerobotics/go-websocket"
	"github.com/pkg/errors"
)

// PacketConn implements the PacketConn interface with a websocket.
type PacketConn struct {
	// ctx bounds the connection's I/O lifetime.
	ctx context.Context
	// ws carries the binary packet messages.
	ws *websocket.Conn
	// laddr is the immutable local address.
	laddr net.Addr
	// raddr is the immutable bound remote address.
	raddr net.Addr

	// rd publishes an immutable read deadline; nil means no deadline.
	rd atomic.Pointer[time.Time]
	// wd publishes an immutable write deadline; nil means no deadline.
	wd atomic.Pointer[time.Time]
}

// NewPacketConn constructs a new packet conn from a WebSocket conn.
func NewPacketConn(ctx context.Context, ws *websocket.Conn, laddr, raddr net.Addr) *PacketConn {
	return &PacketConn{ctx: ctx, ws: ws, laddr: laddr, raddr: raddr}
}

// LocalAddr returns the local network address.
func (c *PacketConn) LocalAddr() net.Addr {
	return c.laddr
}

// ReadMessage reads a single message from the connection.
func (c *PacketConn) ReadMessage() ([]byte, error) {
	ctx, cancel := c.readContext()
	defer cancel()
	_, data, err := c.ws.Read(ctx)
	return data, err
}

// ReadFrom reads one packet into p without an intermediate message buffer. A
// message longer than p fills p, has its remainder discarded so the next call
// starts at a packet boundary, and returns len(p) with io.ErrShortBuffer.
func (c *PacketConn) ReadFrom(p []byte) (n int, addr net.Addr, err error) {
	// Return EOF when the connection context is already closed.
	select {
	case <-c.ctx.Done():
		return 0, nil, io.EOF
	default:
	}

	// Open the next message under the read deadline.
	ctx, cancel := c.readContext()
	defer cancel()
	_, r, err := c.ws.Reader(ctx)
	if err != nil {
		return 0, nil, readError(err)
	}

	// The message reader returns exactly io.EOF at the end of the message, so
	// a short message ends ReadFull with io.EOF or io.ErrUnexpectedEOF. A
	// broken connection wraps its error instead.
	n, err = io.ReadFull(r, p)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return n, c.raddr, nil
	}
	if err != nil {
		return 0, nil, readError(err)
	}

	// p is full: drain the rest of the message to report truncation.
	rest, err := io.Copy(io.Discard, r)
	if err != nil {
		return 0, nil, readError(err)
	}
	if rest != 0 {
		return n, c.raddr, io.ErrShortBuffer
	}
	return n, c.raddr, nil
}

// readContext bounds a read by the connection context and the read deadline.
func (c *PacketConn) readContext() (context.Context, context.CancelFunc) {
	if rd := c.rd.Load(); rd != nil {
		return context.WithDeadline(c.ctx, *rd)
	}
	return c.ctx, func() {}
}

// WriteMessage writes a single message to the connection.
func (c *PacketConn) WriteMessage(msg []byte) error {
	// Apply the configured write deadline to the connection context.
	ctx := c.ctx
	if wd := c.wd.Load(); wd != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, *wd)
		defer cancel()
	}

	// Write the message as a binary WebSocket frame.
	return c.ws.Write(ctx, websocket.MessageBinary, msg)
}

// WriteTo writes a packet with payload p to addr.
// WriteTo can be made to time out and return an Error after a
// fixed time limit. See SetDeadline and SetWriteDeadline.
// On packet-oriented connections, write timeouts are rare.
func (c *PacketConn) WriteTo(p []byte, addr net.Addr) (n int, err error) {
	// Verify that packet writes target the bound remote address.
	if addr != c.raddr {
		as := addr.String()
		rs := c.raddr.String()
		if as != rs {
			return 0, errors.Errorf("packet conn bound to %s and cannot write to %s", rs, as)
		}
	}

	// Write the packet payload after validating its destination.
	if err := c.WriteMessage(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// SetDeadline sets the read and write deadlines associated
// with the connection. It is equivalent to calling both
// SetReadDeadline and SetWriteDeadline.
//
// A deadline is an absolute time after which I/O operations
// fail instead of blocking. The deadline applies to all future
// and pending I/O, not just the immediately following call to
// Read or Write. After a deadline has been exceeded, the
// connection can be refreshed by setting a deadline in the future.
//
// If the deadline is exceeded a call to Read or Write or to other
// I/O methods will return an error that wraps os.ErrDeadlineExceeded.
// The wrapping can be tested using errors.Is(err, os.ErrDeadlineExceeded).
// The error's Timeout method will return true, but there are other possible
// errors for which the Timeout method will return true even if the deadline
// has not been exceeded.
//
// An idle timeout can be implemented by repeatedly extending
// the deadline after successful ReadFrom or WriteTo calls.
//
// A zero value for t means I/O operations will not time out.
func (c *PacketConn) SetDeadline(t time.Time) error {
	// Share one immutable snapshot between both deadline publications.
	var deadline *time.Time
	if !t.IsZero() {
		deadline = new(t)
	}
	c.rd.Store(deadline)
	c.wd.Store(deadline)
	return nil
}

// SetReadDeadline sets the deadline for future ReadFrom calls
// and any currently-blocked ReadFrom call.
// A zero value for t means ReadFrom will not time out.
func (c *PacketConn) SetReadDeadline(t time.Time) error {
	// Publish a fresh snapshot without mutating one a reader still holds.
	var deadline *time.Time
	if !t.IsZero() {
		deadline = new(t)
	}
	c.rd.Store(deadline)
	return nil
}

// SetWriteDeadline sets the deadline for future WriteTo calls
// and any currently-blocked WriteTo call.
// Even if write times out, it may return n > 0, indicating that
// some of the data was successfully written.
// A zero value for t means WriteTo will not time out.
func (c *PacketConn) SetWriteDeadline(t time.Time) error {
	// Publish a fresh snapshot without mutating one a writer still holds.
	var deadline *time.Time
	if !t.IsZero() {
		deadline = new(t)
	}
	c.wd.Store(deadline)
	return nil
}

// Close closes the connection.
func (c *PacketConn) Close() error {
	_ = c.ws.Close(websocket.StatusGoingAway, "goodbye")
	return nil
}

// readError translates a clean read closure to io.EOF.
func readError(err error) error {
	if isCleanReadClose(err) {
		return io.EOF
	}
	return err
}

// isCleanReadClose returns true if the error is an expected read close:
// cancellation, EOF, or a normal WebSocket closure status.
func isCleanReadClose(err error) bool {
	// Treat cancellation, EOF, and normal closure as clean reads.
	if errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
		return true
	}

	// Recognize normal WebSocket closure statuses.
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return true
	default:
		return false
	}
}

// _ is a type assertion
var _ net.PacketConn = (*PacketConn)(nil)
