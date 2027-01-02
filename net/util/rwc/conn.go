package rwc

import (
	"context"
	"io"
	"net"
	"sync"
	"time"

	"github.com/s4wave/spacewave/net/util/deadline"
)

// connPktSize is the size of the buffers to use for packets for the Conn.
const connPktSize = 2048

// Conn implements a Conn with a buffered ReadWriteCloser.
type Conn struct {
	// ctx is the context.
	ctx context.Context
	// ctxCancel is the context canceler.
	ctxCancel context.CancelFunc
	// rwc is the read-write-closer.
	rwc io.ReadWriteCloser
	// laddr is the local addr.
	laddr net.Addr
	// raddr is the remote addr.
	raddr net.Addr

	ar       sync.Pool          // packet arena holding *[]byte
	rd       *deadline.Deadline // read deadline, applied to pending reads
	packetCh chan *[]byte       // packet ch
	restMtx  sync.Mutex         // guards rest
	rest     []byte             // received bytes the last Read had no room for
	closeErr error
}

// NewConn constructs a new packet conn and starts the rx pump.
func NewConn(
	ctx context.Context,
	rwc io.ReadWriteCloser,
	laddr, raddr net.Addr,
	bufferPacketN int,
) *Conn {
	// Prepare the Conn lifetime and receive queue capacity.
	ctx, ctxCancel := context.WithCancel(ctx) //nolint:gosec // cancel stored on Conn and called by Close
	if bufferPacketN <= 0 {
		bufferPacketN = 10
	}

	// Start the Conn receive pump on the underlying stream.
	c := &Conn{
		ctx:       ctx,
		ctxCancel: ctxCancel,
		rd:        deadline.New(ctx),
		rwc:       rwc,
		laddr:     laddr,
		raddr:     raddr,
		packetCh:  make(chan *[]byte, bufferPacketN),
	}
	go func() {
		_ = c.rxPump()
	}()
	return c
}

// LocalAddr returns the local network address.
func (p *Conn) LocalAddr() net.Addr {
	return p.laddr
}

// RemoteAddr returns the bound remote network address.
func (p *Conn) RemoteAddr() net.Addr {
	return p.raddr
}

// Read reads data from the connection.
// Read can be made to time out and return an error after a fixed
// time limit. See SetDeadline and SetReadDeadline.
func (p *Conn) Read(b []byte) (n int, err error) {
	// Return the rest of a payload that the previous buffer could not hold.
	p.restMtx.Lock()
	n = copy(b, p.rest)
	p.rest = p.rest[n:]
	p.restMtx.Unlock()
	if n != 0 || len(b) == 0 {
		return n, nil
	}

	// Wait for a payload, observing deadline changes while blocked.
	pktBufp, ok, err := readPacket(p.rd, p.packetCh)
	if err != nil {
		return 0, err
	}
	if !ok {
		err = p.closeErr
		if err == nil {
			err = io.EOF
		}
		return 0, err
	}

	// Copy the payload into the caller's buffer, keep what does not fit for the
	// next Read, and release its arena slot.
	pkt := *pktBufp
	n = copy(b, pkt)
	if n < len(pkt) {
		p.restMtx.Lock()
		p.rest = append(p.rest, pkt[n:]...)
		p.restMtx.Unlock()
	}
	p.putArenaBuf(pktBufp)
	return n, nil
}

// Write writes data to the connection.
func (p *Conn) Write(pkt []byte) (n int, err error) {
	// Write the complete payload, retrying partial writes.
	if len(pkt) == 0 {
		return 0, nil
	}

	// Continue writing until the entire payload is transmitted.
	written := 0
	for written < len(pkt) {
		n, err = p.rwc.Write(pkt[written:])
		written += n
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// SetDeadline sets the read deadline associated with the connection.
// It is equivalent to calling SetReadDeadline.
//
// Write deadlines are not supported. See SetWriteDeadline.
//
// A zero value for t means Read will not time out.
func (p *Conn) SetDeadline(t time.Time) error {
	return p.SetReadDeadline(t)
}

// SetReadDeadline sets the deadline for future Read calls
// and any currently-blocked Read call.
// A zero value for t means Read will not time out.
func (p *Conn) SetReadDeadline(t time.Time) error {
	p.rd.Set(t)
	return nil
}

// SetWriteDeadline is a no-op: Conn does not support write deadlines,
// because writes go through a plain blocking ReadWriteCloser.
func (p *Conn) SetWriteDeadline(t time.Time) error {
	return nil
}

// Close closes the connection.
// Any blocked ReadFrom or WriteTo operations will be unblocked and return errors.
func (p *Conn) Close() error {
	p.ctxCancel()
	return p.rwc.Close()
}

// getArenaBuf returns a pooled buffer pointer with at least the given size.
func (p *Conn) getArenaBuf(size int) *[]byte {
	// Recover a reusable packet buffer pointer from the connection arena.
	var bufp *[]byte
	if v := p.ar.Get(); v != nil {
		bufp = v.(*[]byte)
	} else {
		bufp = new([]byte)
	}

	// Resize the packet buffer to the requested size or its full capacity.
	buf := *bufp
	if size != 0 {
		if cap(buf) < size {
			buf = make([]byte, size)
		} else {
			buf = buf[:size]
		}
	} else {
		buf = buf[:cap(buf)]
	}
	*bufp = buf
	return bufp
}

// putArenaBuf returns bufp to the packet arena unless its capacity exceeds
// maxPooledPacketBufCap.
func (p *Conn) putArenaBuf(bufp *[]byte) {
	if bufp == nil || cap(*bufp) > maxPooledPacketBufCap {
		return
	}
	p.ar.Put(bufp)
}

// rxPump receives messages from the underlying connection.
func (p *Conn) rxPump() (rerr error) {
	defer func() {
		p.closeErr = rerr
		close(p.packetCh)
	}()

	// Read packets until cancellation or the underlying stream closes.
	for {
		select {
		case <-p.ctx.Done():
			return p.ctx.Err()
		default:
		}

		// Read into a reusable packet buffer and enqueue received bytes.
		pktBufp := p.getArenaBuf(int(connPktSize))
		n, err := p.rwc.Read(*pktBufp)
		if n == 0 {
			p.putArenaBuf(pktBufp)
		} else {
			*pktBufp = (*pktBufp)[:n]
			select {
			case <-p.ctx.Done():
				p.putArenaBuf(pktBufp)
				return context.Canceled
			case p.packetCh <- pktBufp:
			}
		}
		if err != nil {
			return err
		}
	}
}

// _ is a type assertion
var _ net.Conn = (*Conn)(nil)
