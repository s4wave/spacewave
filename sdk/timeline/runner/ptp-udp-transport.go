package s4wave_timeline_runner

import (
	"context"
	"net"
	"time"

	"github.com/pkg/errors"
)

// ptpUDPReadPollInterval bounds how long a UDP ReadFrom waits before checking
// context cancellation.
const ptpUDPReadPollInterval = 25 * time.Millisecond

// PTPUDPTransport implements PTPTransport over two UDP net.PacketConn sockets
// (event port and general port), stamping received packets with clock.
type PTPUDPTransport struct {
	// eventConn is the UDP socket carrying timed event messages (port 319).
	eventConn net.PacketConn
	// generalConn is the UDP socket carrying general messages (port 320).
	generalConn net.PacketConn
	// clock supplies local receive timestamps in nanoseconds.
	clock ClockFunc
}

// NewPTPUDPTransport wraps eventConn and generalConn as a PTPUDPTransport.
// When clock is nil, DefaultClock is used.
func NewPTPUDPTransport(eventConn, generalConn net.PacketConn, clock ClockFunc) (*PTPUDPTransport, error) {
	// Require both event and general sockets to be non-nil.
	if eventConn == nil || generalConn == nil {
		return nil, errors.New("ptp udp transport requires both event and general sockets")
	}
	if clock == nil {
		clock = DefaultClock
	}
	return &PTPUDPTransport{
		eventConn:   eventConn,
		generalConn: generalConn,
		clock:       clock,
	}, nil
}

// ListenPTPUDPTransport binds two UDP sockets at eventAddr and generalAddr
// (for example "127.0.0.1:0" in loopback tests or ":319" / ":320" on LAN).
func ListenPTPUDPTransport(eventAddr, generalAddr string, clock ClockFunc) (*PTPUDPTransport, error) {
	// Bind the event UDP socket first.
	evConn, err := net.ListenPacket("udp4", eventAddr)
	if err != nil {
		return nil, errors.Wrap(err, "listen ptp event udp")
	}

	// Bind the general UDP socket, closing eventConn on error.
	genConn, err := net.ListenPacket("udp4", generalAddr)
	if err != nil {
		_ = evConn.Close()
		return nil, errors.Wrap(err, "listen ptp general udp")
	}
	return NewPTPUDPTransport(evConn, genConn, clock)
}

// EventAddr returns the local address bound to the event socket.
func (t *PTPUDPTransport) EventAddr() net.Addr {
	return t.eventConn.LocalAddr()
}

// GeneralAddr returns the local address bound to the general socket.
func (t *PTPUDPTransport) GeneralAddr() net.Addr {
	return t.generalConn.LocalAddr()
}

// SendEvent transmits an event datagram to dst.
func (t *PTPUDPTransport) SendEvent(ctx context.Context, pkt []byte, dst net.Addr) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := t.eventConn.WriteTo(pkt, dst)
	return err
}

// RecvEvent reads one event datagram and stamps its local arrival time.
func (t *PTPUDPTransport) RecvEvent(ctx context.Context, buf []byte) (int, net.Addr, int64, error) {
	return readPacketWithContext(ctx, t.eventConn, buf, t.clock)
}

// SendGeneral transmits a general datagram to dst.
func (t *PTPUDPTransport) SendGeneral(ctx context.Context, pkt []byte, dst net.Addr) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := t.generalConn.WriteTo(pkt, dst)
	return err
}

// RecvGeneral reads one general datagram and stamps its local arrival time.
func (t *PTPUDPTransport) RecvGeneral(ctx context.Context, buf []byte) (int, net.Addr, int64, error) {
	return readPacketWithContext(ctx, t.generalConn, buf, t.clock)
}

// Close closes both underlying UDP sockets.
func (t *PTPUDPTransport) Close() error {
	// Close both sockets and return the first error encountered.
	evErr := t.eventConn.Close()
	genErr := t.generalConn.Close()
	if evErr != nil {
		return evErr
	}
	return genErr
}

// readPacketWithContext reads from conn until a packet arrives or ctx ends,
// stamping the arrival time with clock immediately on read completion.
func readPacketWithContext(ctx context.Context, conn net.PacketConn, buf []byte, clock ClockFunc) (int, net.Addr, int64, error) {
	// Loop with short read deadlines so context cancellation unblocks promptly.
	for {
		if err := ctx.Err(); err != nil {
			return 0, nil, 0, err
		}
		deadline := time.Now().Add(ptpUDPReadPollInterval)
		if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
			deadline = ctxDeadline
		}
		_ = conn.SetReadDeadline(deadline)
		n, addr, err := conn.ReadFrom(buf)
		recvNs := clock()
		if err == nil {
			return n, addr, recvNs, nil
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			continue
		}
		return 0, nil, 0, err
	}
}

// _ is a type assertion.
var _ PTPTransport = (*PTPUDPTransport)(nil)
