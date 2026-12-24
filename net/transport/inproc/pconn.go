package inproc

import (
	"context"
	"io"
	"net"
	"os"
	"time"

	"github.com/s4wave/spacewave/net/util/deadline"
)

// packetConn implements net.PacketConn.
type packetConn struct {
	// ctx is the context.
	ctx context.Context
	// ctxCancel is the context canceler.
	ctxCancel context.CancelFunc
	// localAddr is the local address.
	localAddr net.Addr

	// rd is the read deadline, applied to pending reads.
	rd *deadline.Deadline
	// wd is the write deadline, applied to pending writes.
	wd *deadline.Deadline

	// packetCh is the packet channel.
	packetCh chan *incPacket
	// writer is the writer.
	// if the remote is unknown will return AddrError
	writer func(ctx context.Context, p []byte, addr net.Addr) (int, error)
}

// newPacketConn constructs a new packet conn.
func newPacketConn(
	rctx context.Context,
	localAddr net.Addr,
	writer func(ctx context.Context, p []byte, addr net.Addr) (int, error),
) *packetConn {
	ctx, ctxCancel := context.WithCancel(rctx)
	return &packetConn{
		ctx:       ctx,
		ctxCancel: ctxCancel,
		rd:        deadline.New(ctx),
		wd:        deadline.New(ctx),
		localAddr: localAddr,
		writer:    writer,

		packetCh: make(chan *incPacket, 10),
	}
}

// incPacket is an incoming packet.
type incPacket struct {
	// addr is the packet sender.
	addr net.Addr
	// data is the copied packet payload.
	data []byte
}

// ReadFrom reads a packet from the connection,
// copying the payload into p. It returns the number of
// bytes copied into p and the return address that
// was on the packet.
// It returns the number of bytes read (0 <= n <= len(p))
// and any error encountered. Callers should always process
// the n > 0 bytes returned before considering the error err.
// ReadFrom can be made to time out and return
// an Error with Timeout() == true after a fixed time limit.
// See SetDeadline and SetReadDeadline.
func (c *packetConn) ReadFrom(p []byte) (n int, addr net.Addr, err error) {
	// Wait for a packet, Close, or the read deadline as it stands meanwhile.
	// An ended context fails the read even when a packet is queued.
	ctx := c.rd.Context()
	if ctx.Err() != nil {
		return 0, nil, contextError(ctx)
	}
	var pkt *incPacket
	select {
	case <-ctx.Done():
		return 0, nil, contextError(ctx)
	case pkt = <-c.packetCh:
	}

	// Copy the packet payload and report truncation.
	copy(p, pkt.data)
	if len(p) < len(pkt.data) {
		return len(p), pkt.addr, io.ErrShortBuffer
	}
	return len(pkt.data), pkt.addr, nil
}

// HandlePacket intakes a packet, returning it from ReadFrom. It waits while the
// queue is full, and returns net.ErrClosed once this endpoint has closed, since
// nothing reads the queue after that. A sender left waiting would keep its QUIC
// connection open past the idle timeout: quic-go finishes the pending write
// before it ends a connection.
func (c *packetConn) HandlePacket(ctx context.Context, p []byte, addr net.Addr) (int, error) {
	// Refuse packets for a closed endpoint even when the queue has room.
	if c.ctx.Err() != nil {
		return 0, net.ErrClosed
	}

	// Copy the payload before publishing it to readers.
	data := make([]byte, len(p))
	copy(data, p)
	pkt := &incPacket{data: data, addr: addr}

	// Publish the packet unless the caller cancels or this endpoint closes.
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-c.ctx.Done():
		return 0, net.ErrClosed
	case c.packetCh <- pkt:
		return len(data), nil
	}
}

// WriteTo writes a packet with payload p to addr.
// WriteTo can be made to time out and return
// an Error with Timeout() == true after a fixed time limit.
// See SetDeadline and SetWriteDeadline.
// On packet-oriented connections, write timeouts are rare.
func (c *packetConn) WriteTo(p []byte, addr net.Addr) (n int, err error) {
	// Route the packet under the write deadline as it stands meanwhile.
	ctx := c.wd.Context()
	n, err = c.writer(ctx, p, addr)
	if err != nil && ctx.Err() != nil {
		err = contextError(ctx)
	}
	return n, err
}

// LocalAddr returns the local network address.
func (c *packetConn) LocalAddr() net.Addr {
	return c.localAddr
}

// SetDeadline sets the read and write deadlines associated
// with the connection. It is equivalent to calling both
// SetReadDeadline and SetWriteDeadline.
//
// A deadline is an absolute time after which I/O operations
// fail with a timeout (see type Error) instead of
// blocking. The deadline applies to all future and pending
// I/O, not just the immediately following call to ReadFrom or
// WriteTo. After a deadline has been exceeded, the connection
// can be refreshed by setting a deadline in the future.
//
// An idle timeout can be implemented by repeatedly extending
// the deadline after successful ReadFrom or WriteTo calls.
//
// A zero value for t means I/O operations will not time out.
func (c *packetConn) SetDeadline(t time.Time) error {
	c.rd.Set(t)
	c.wd.Set(t)
	return nil
}

// SetReadDeadline sets the deadline for future ReadFrom calls
// and any currently-blocked ReadFrom call.
// A zero value for t means ReadFrom will not time out.
func (c *packetConn) SetReadDeadline(t time.Time) error {
	c.rd.Set(t)
	return nil
}

// SetWriteDeadline sets the deadline for future WriteTo calls
// and any currently-blocked WriteTo call.
// Even if write times out, it may return n > 0, indicating that
// some of the data was successfully written.
// A zero value for t means WriteTo will not time out.
func (c *packetConn) SetWriteDeadline(t time.Time) error {
	c.wd.Set(t)
	return nil
}

// Close closes the connection.
// Any blocked ReadFrom or WriteTo operations will be unblocked and return errors.
func (c *packetConn) Close() error {
	c.ctxCancel()
	return nil
}

// contextError returns os.ErrDeadlineExceeded when the deadline ended ctx,
// and ctx.Err() when Close or the parent context did.
func contextError(ctx context.Context) error {
	if context.Cause(ctx) == os.ErrDeadlineExceeded {
		return os.ErrDeadlineExceeded
	}
	return ctx.Err()
}

// _ is a type assertion
var _ net.PacketConn = (*packetConn)(nil)
