package s4wave_timeline_sacn

import (
	"context"
	"net"

	"github.com/pkg/errors"
)

// UDPTransport sends E1.31 packets on a UDP socket, either to one fixed
// destination or to each universe's multicast group.
type UDPTransport struct {
	// conn is the sending socket.
	conn net.PacketConn
	// dest is the fixed unicast destination, or nil for multicast.
	dest net.Addr
}

// NewUDPTransport sends on conn to dest, or to each universe's E1.31
// multicast group when dest is nil. The caller owns conn.
func NewUDPTransport(conn net.PacketConn, dest net.Addr) *UDPTransport {
	return &UDPTransport{conn: conn, dest: dest}
}

// ListenUDPTransport opens a UDP socket on an ephemeral local port and sends
// to destination (host:port), or to the multicast groups when it is empty.
// Close releases the socket.
func ListenUDPTransport(destination string) (*UDPTransport, error) {
	// Resolve the optional unicast destination.
	var dest net.Addr
	if destination != "" {
		addr, err := net.ResolveUDPAddr("udp", destination)
		if err != nil {
			return nil, errors.Wrap(err, "resolve sacn destination")
		}
		dest = addr
	}

	// Open the sending socket.
	conn, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, errors.Wrap(err, "listen sacn udp")
	}
	return NewUDPTransport(conn, dest), nil
}

// SendPacket writes pkt to the destination for universe.
func (t *UDPTransport) SendPacket(_ context.Context, universe uint16, pkt []byte) error {
	// Pick the fixed destination or the universe's multicast group.
	dest := t.dest
	if dest == nil {
		dest = MulticastAddr(universe)
	}
	_, err := t.conn.WriteTo(pkt, dest)
	return err
}

// Close closes the sending socket.
func (t *UDPTransport) Close() error {
	return t.conn.Close()
}

// _ is a type assertion.
var _ Transport = (*UDPTransport)(nil)
