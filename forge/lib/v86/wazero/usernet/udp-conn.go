package usernet

import (
	"net"
	"net/netip"
	"sync"
	"time"
)

// udpIdleTimeout closes a flow without traffic, as a NAT does (RFC 4787). UDP
// has no other end of a conversation.
const udpIdleTimeout = 5 * time.Minute

// udpConn relays one guest UDP flow to a host UDP socket.
type udpConn struct {
	stack *Stack
	key   string
	host  net.Conn

	hsrc  [6]byte
	hdest [6]byte
	psrc  netip.Addr
	pdest netip.Addr
	sport uint16
	dport uint16

	mtx    sync.Mutex
	closed bool
}

// newUDPConn builds the relay from the packet's addresses reversed.
func newUDPConn(stack *Stack, key string, host net.Conn, packet *ethPacket) *udpConn {
	return &udpConn{
		stack: stack,
		key:   key,
		host:  host,
		hsrc:  routerMAC,
		hdest: packet.src,
		psrc:  packet.ipv4.dest,
		pdest: packet.ipv4.src,
		sport: packet.ipv4.udp.dport,
		dport: packet.ipv4.udp.sport,
	}
}

// start launches the host-to-guest read loop on its own goroutine.
func (c *udpConn) start() {
	go c.readLoop()
}

// write forwards guest payload bytes to the host socket.
func (c *udpConn) write(dat []byte) {
	// Check the UDP socket state under the flow lock before writing.
	c.mtx.Lock()
	closed := c.closed
	c.mtx.Unlock()
	if closed {
		return
	}

	// Forward the guest UDP payload and release the relay on a write failure.
	c.extend()
	_, err := c.host.Write(dat)
	if err != nil {
		c.stack.releaseUDP(c.key, c)
		err = c.close()
		if err != nil {
			c.stack.le.WithError(err).Debug("close udp after write error")
		}
	}
}

// close shuts the host socket exactly once and marks the flow closed.
func (c *udpConn) close() error {
	// Mark the UDP socket closed under the flow lock before releasing it.
	c.mtx.Lock()
	if c.closed {
		c.mtx.Unlock()
		return nil
	}
	c.closed = true
	c.mtx.Unlock()
	return c.host.Close()
}

// extend postpones the end of the flow after traffic in either direction.
func (c *udpConn) extend() {
	if err := c.host.SetReadDeadline(time.Now().Add(udpIdleTimeout)); err != nil {
		c.stack.le.WithError(err).Debug("extend udp flow")
	}
}

// readLoop pumps host datagrams back toward the guest until the host socket
// returns an error or the flow is idle for udpIdleTimeout.
func (c *udpConn) readLoop() {
	buf := make([]byte, defaultMTU-ipv4HeaderSize-udpHeaderSize)
	for {
		n, err := c.host.Read(buf)
		if n > 0 {
			c.extend()
			c.stack.sendUDP(c, buf[:n])
		}
		if err != nil {
			c.stack.releaseUDP(c.key, c)
			closeErr := c.close()
			if closeErr != nil {
				c.stack.le.WithError(closeErr).Debug("close udp after read error")
			}
			return
		}
	}
}
