package s4wave_timeline_runner

import (
	"context"
	"net"
)

// PTPTransport abstracts the IEEE 1588v2 event (port 319) and general (port
// 320) datagram channels so PTPClockProvider and PTPMaster can run over real
// LAN UDP sockets, UDP loopback sockets, or deterministic in-memory transports.
type PTPTransport interface {
	// SendEvent transmits a timed event packet (Sync or Delay_Req) to dst.
	SendEvent(ctx context.Context, pkt []byte, dst net.Addr) error
	// RecvEvent reads one event packet into buf and returns the byte count,
	// sender address, and local receive timestamp in nanoseconds.
	RecvEvent(ctx context.Context, buf []byte) (int, net.Addr, int64, error)
	// SendGeneral transmits a general packet (Follow_Up or Delay_Resp) to dst.
	SendGeneral(ctx context.Context, pkt []byte, dst net.Addr) error
	// RecvGeneral reads one general packet into buf and returns the byte count,
	// sender address, and local receive timestamp in nanoseconds.
	RecvGeneral(ctx context.Context, buf []byte) (int, net.Addr, int64, error)
	// Close releases the underlying transport sockets or channels.
	Close() error
}
