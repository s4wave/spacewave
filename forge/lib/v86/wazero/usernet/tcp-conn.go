package usernet

import (
	"bytes"
	"net"
	"net/netip"
	"sync"
)

const (
	// tcpSegmentSize is the largest payload of one segment toward the guest.
	tcpSegmentSize = defaultMTU - ipv4HeaderSize - tcpHeaderSize
	// hostBufferSize bounds the guest bytes that wait for the host socket. It is
	// the largest window that fits a segment without window scaling.
	hostBufferSize = 0xffff
	// guestBufferSize bounds the host bytes that wait for the guest.
	guestBufferSize = 256 << 10
)

// tcpConn bridges one guest TCP flow to a host TCP socket: tcpConn terminates
// the guest TCP connection. The guest CPU calls process, which never waits for
// the host socket: readLoop and writeLoop move the bytes of each direction.
type tcpConn struct {
	stack *Stack
	key   string
	host  net.Conn

	hsrc  [6]byte
	hdest [6]byte
	psrc  netip.Addr
	pdest netip.Addr
	sport uint16
	dport uint16

	// startSeq is the guest initial sequence number.
	startSeq uint32

	mtx sync.Mutex
	// changed signals readLoop and writeLoop that the fields below changed.
	changed *sync.Cond
	// state is the TCP state mirrored from v86's browser stack.
	state string
	// seq is the next sequence number for guest-inbound data.
	seq uint32
	// ack is the next expected guest sequence number.
	ack uint32
	// guestWindow is the last receive window the guest advertised.
	guestWindow uint16
	// lastAck tracks acknowledged guest-inbound bytes.
	lastAck uint32
	// haveLastAck distinguishes a zero ACK from no ACK yet.
	haveLastAck bool
	// sendBuffer contains host data waiting for guest ACKs.
	sendBuffer bytes.Buffer
	// pending indicates one guest-inbound segment is awaiting ACK.
	pending bool
	// inActiveClose indicates a FIN has been requested toward the guest.
	inActiveClose bool
	// delayedSendFIN holds FIN until pending data is ACKed.
	delayedSendFIN bool
	// delayedState is the state entered when the delayed FIN is sent.
	delayedState string
	// hostBuffer contains acknowledged guest data for writeLoop to take.
	hostBuffer []byte
	// writing is the length of the data writeLoop took and has not written yet.
	writing int
	// guestDone indicates the guest sends no more data.
	guestDone bool
	// closed indicates the host socket has been closed.
	closed bool
}

// newTCPConn builds the connection in SYN-received state from the SYN packet.
func newTCPConn(stack *Stack, key string, host net.Conn, packet *ethPacket) *tcpConn {
	c := &tcpConn{
		stack:       stack,
		key:         key,
		host:        host,
		hsrc:        routerMAC,
		hdest:       packet.src,
		psrc:        packet.ipv4.dest,
		pdest:       packet.ipv4.src,
		sport:       packet.ipv4.tcp.dport,
		dport:       packet.ipv4.tcp.sport,
		startSeq:    packet.ipv4.tcp.seq,
		state:       tcpStateSynReceived,
		seq:         1338,
		ack:         packet.ipv4.tcp.seq + 1,
		guestWindow: packet.ipv4.tcp.winsize,
	}
	c.changed = sync.NewCond(&c.mtx)
	return c
}

// accept answers the guest's SYN with a SYN-ACK and enters established state
// without waiting for the final ACK.
func (c *tcpConn) accept() {
	// The SYN-ACK takes the sequence number before the first data byte.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.state = tcpStateEstablished
	reply := c.replyLocked(tcpFlagSYN | tcpFlagACK)
	reply.seq--
	c.stack.sendTCP(c, reply, nil, tcpSegmentSize)
}

// start launches the loops that serve the host socket.
func (c *tcpConn) start() {
	go c.readLoop()
	go c.writeLoop()
}

// process services one inbound segment: ACK accounting, FIN handling, and
// payload forwarding.
func (c *tcpConn) process(packet *ethPacket) {
	// Apply the segment, then send what it made room for.
	c.mtx.Lock()
	reset := c.processLocked(packet.ipv4.tcp)
	c.pumpLocked()
	c.changed.Broadcast()
	c.mtx.Unlock()

	// Close the host socket of a flow the guest reset.
	if reset {
		c.release()
	}
}

// processLocked applies one guest segment and reports whether the guest reset
// the connection.
func (c *tcpConn) processLocked(tcp *tcpPacket) bool {
	// Drop the flow on a guest reset, and reset segments received after it closed.
	if tcpFlag(tcp, tcpFlagRST) {
		return true
	}
	if c.state == tcpStateClosed {
		c.stack.sendTCP(c, c.replyLocked(tcpFlagRST), nil, 0)
		return false
	}

	// Ignore repeated guest TCP handshake requests on this flow.
	if tcpFlag(tcp, tcpFlagSYN) {
		return false
	}

	// Retire the host bytes the guest acknowledged, and its FIN.
	if tcpFlag(tcp, tcpFlagACK) {
		c.guestWindow = tcp.winsize
		finAcked := tcp.ack == c.seq
		c.consumeAckLocked(tcp)
		switch c.state {
		case tcpStateFinWait1:
			if finAcked {
				c.state = tcpStateFinWait2
			}
		case tcpStateClosing, tcpStateLastAck:
			if finAcked {
				c.state = tcpStateClosed
				return false
			}
		}
	}

	// Answer a repeated segment or a probe with the expected sequence number.
	if c.ack != tcp.seq {
		c.stack.sendTCP(c, c.replyLocked(tcpFlagACK), nil, 0)
		return false
	}

	// Take as much of the payload as fits the window for the host socket. The
	// guest sends the rest again.
	if tcpFlag(tcp, tcpFlagACK) && len(tcp.data) > 0 && !c.guestDone {
		data := tcp.data[:min(len(tcp.data), c.windowLocked())]
		c.hostBuffer = append(c.hostBuffer, data...)
		c.ack += uint32(len(data)) //nolint:gosec // TCP receive data is bounded by the negotiated guest MSS.
		if len(data) < len(tcp.data) || !tcpFlag(tcp, tcpFlagFIN) {
			c.stack.sendTCP(c, c.replyLocked(tcpFlagACK), nil, 0)
			return false
		}
	}

	// Apply the FIN that follows the payload.
	if tcpFlag(tcp, tcpFlagFIN) {
		c.processFINLocked()
	}
	return false
}

// processFINLocked applies a guest FIN. After it writeLoop hands the host what
// the guest sent and then half-closes or closes the host socket.
func (c *tcpConn) processFINLocked() {
	// Choose the next state, and reset the flow when the FIN arrives in another.
	flags := byte(tcpFlagACK)
	switch c.state {
	case tcpStateEstablished:
		c.state = tcpStateCloseWait
	case tcpStateFinWait1:
		c.state = tcpStateClosing
	case tcpStateFinWait2:
		c.state = tcpStateClosed
	default:
		c.state = tcpStateClosed
		flags = tcpFlagRST
	}

	// Acknowledge the FIN, which takes one sequence number.
	c.ack++
	c.guestDone = true
	c.stack.sendTCP(c, c.replyLocked(flags), nil, 0)
}

// writeFromHost queues host data for the guest. It waits while the guest has
// not yet taken guestBufferSize bytes.
func (c *tcpConn) writeFromHost(dat []byte) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	for c.sendBuffer.Len() >= guestBufferSize && c.state != tcpStateClosed && !c.closed {
		c.changed.Wait()
	}
	if c.state != tcpStateClosed && !c.closed {
		_, _ = c.sendBuffer.Write(dat)
		c.pumpLocked()
	}
}

// closeFromHost begins an active close: send or defer FIN per pending data.
func (c *tcpConn) closeFromHost() {
	// Close once.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.inActiveClose {
		return
	}
	c.inActiveClose = true

	// Choose the state to enter with the FIN. A closed flow needs none.
	next := tcpStateFinWait1
	switch c.state {
	case tcpStateCloseWait:
		next = tcpStateLastAck
	case tcpStateClosed:
		return
	}

	// Send the FIN after the data that waits for the guest.
	if c.sendBuffer.Len() != 0 || c.pending {
		c.delayedSendFIN = true
		c.delayedState = next
		return
	}
	c.sendFINLocked(next)
}

// sendFINLocked sends the FIN, which takes one sequence number, and enters next.
func (c *tcpConn) sendFINLocked(next string) {
	c.state = next
	c.stack.sendTCP(c, c.replyLocked(tcpFlagACK|tcpFlagFIN), nil, 0)
	c.seq++
}

// closeHost closes the host socket exactly once and ends both loops.
func (c *tcpConn) closeHost() error {
	// Mark the TCP host socket closed under the flow lock before releasing it.
	c.mtx.Lock()
	if c.closed {
		c.mtx.Unlock()
		return nil
	}
	c.closed = true
	c.changed.Broadcast()
	c.mtx.Unlock()
	return c.host.Close()
}

// readLoop pumps host bytes toward the guest until the host socket ends.
func (c *tcpConn) readLoop() {
	buf := make([]byte, tcpSegmentSize)
	for {
		n, err := c.host.Read(buf)
		if n > 0 {
			c.writeFromHost(buf[:n])
		}
		if err != nil {
			c.closeFromHost()
			return
		}
	}
}

// writeLoop pumps guest bytes toward the host. Once the guest sends no more, it
// half-closes the host socket, and closes it when the whole flow is closed.
func (c *tcpConn) writeLoop() {
	// Write until the guest is done or the host socket closes.
	for {
		// Take what the guest sent.
		c.mtx.Lock()
		for len(c.hostBuffer) == 0 && !c.guestDone && !c.closed {
			c.changed.Wait()
		}
		data := c.hostBuffer
		c.hostBuffer, c.writing = nil, len(data)
		closed := c.closed
		c.mtx.Unlock()
		if closed {
			return
		}
		if len(data) == 0 {
			break
		}

		// Write it, and tell a guest that ran out of window to continue.
		if _, err := c.host.Write(data); err != nil {
			c.release()
			return
		}
		c.mtx.Lock()
		full := c.windowLocked() < tcpSegmentSize
		c.writing = 0
		if full && c.windowLocked() >= tcpSegmentSize && !c.guestDone {
			c.stack.sendTCP(c, c.replyLocked(tcpFlagACK), nil, 0)
		}
		c.mtx.Unlock()
	}

	// Tell the host that the guest is done.
	if cw, ok := c.host.(interface{ CloseWrite() error }); ok {
		if err := cw.CloseWrite(); err != nil {
			c.stack.le.WithError(err).Debug("tcp close write")
		}
	}

	// Close the host socket once the guest has taken everything too.
	c.mtx.Lock()
	for c.state != tcpStateClosed && !c.closed {
		c.changed.Wait()
	}
	c.mtx.Unlock()
	c.release()
}

// consumeAckLocked advances past acknowledged send-buffer bytes. It ignores an
// old or repeated ACK.
func (c *tcpConn) consumeAckLocked(tcp *tcpPacket) {
	// Take the first ACK as the base of the later ones.
	if !c.haveLastAck {
		c.lastAck = tcp.ack
		c.haveLastAck = true
		return
	}
	acked := int32(tcp.ack - c.lastAck) //nolint:gosec // TCP sequence arithmetic intentionally interprets the uint32 delta as signed.
	if acked <= 0 {
		return
	}

	// Retire the acknowledged bytes. The guest also acknowledges a FIN.
	c.lastAck = tcp.ack
	acked = min(acked, int32(c.sendBuffer.Len())) //nolint:gosec // guestBufferSize bounds the buffer.
	c.sendBuffer.Next(int(acked))
	c.seq += uint32(acked) //nolint:gosec // acked is not negative here.
	c.pending = false

	// Send the FIN that waited for them.
	if c.delayedSendFIN && c.sendBuffer.Len() == 0 {
		c.delayedSendFIN = false
		c.sendFINLocked(c.delayedState)
	}
}

// pumpLocked sends the next segment of buffered host data once the guest has
// acknowledged the last one and advertises room for it. A guest that discards a
// segment would wait for it forever, since nothing sends it again.
func (c *tcpConn) pumpLocked() {
	// Require queued host data, no pending guest acknowledgment and a window.
	size := min(c.sendBuffer.Len(), tcpSegmentSize, int(c.guestWindow))
	if size == 0 || c.pending || c.state == tcpStateClosed {
		return
	}

	// Send the queued TCP payload and await the guest acknowledgment.
	dat := bytes.Clone(c.sendBuffer.Bytes()[:size])
	c.stack.sendTCP(c, c.replyLocked(tcpFlagACK|tcpFlagPSH), dat, 0)
	c.pending = true
}

// windowLocked returns how many more guest bytes the connection takes.
func (c *tcpConn) windowLocked() int {
	return hostBufferSize - len(c.hostBuffer) - c.writing
}

// replyLocked builds an empty segment with current sequence numbers.
func (c *tcpConn) replyLocked(flags byte) *tcpPacket {
	return &tcpPacket{
		sport:   c.sport,
		dport:   c.dport,
		seq:     c.seq,
		ack:     c.ack,
		flags:   flags,
		winsize: uint16(c.windowLocked()), //nolint:gosec // the window is at most hostBufferSize.
	}
}

// release unregisters the flow and closes the host socket.
func (c *tcpConn) release() {
	c.stack.releaseTCP(c.key, c)
	if err := c.closeHost(); err != nil {
		c.stack.le.WithError(err).Debug("tcp close host")
	}
}
