// Package usernet implements a small usermode L2 network stack for v86 guests.
package usernet

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"strconv"
	"sync"

	"github.com/sirupsen/logrus"
)

// Stack is the usermode network stack bridging guest L2 frames to host sockets.
type Stack struct {
	// cfg is the normalized stack configuration.
	cfg Config
	// inbound delivers synthesized Ethernet frames to the guest.
	inbound func(frame []byte)
	// le receives optional diagnostic logs.
	le *logrus.Entry

	// ctx owns all host socket read loops.
	ctx context.Context
	// cancel tears down host socket read loops.
	cancel context.CancelFunc

	// mtx guards the fields below.
	mtx sync.Mutex
	// closed indicates Close has been called.
	closed bool
	// udp maps guest UDP tuples to host sockets.
	udp map[string]*udpConn
	// tcp maps guest TCP tuples to host sockets.
	tcp map[string]*tcpConn
	// dialing holds the guest TCP tuples whose host socket is being opened.
	dialing map[string]struct{}
	// lookups counts the running dials and DNS queries.
	lookups int
}

// maxLookups bounds the dials and DNS queries that run at once. The guest
// repeats a SYN or a query that gets no answer.
const maxLookups = 256

// New constructs a Stack. A nil le is replaced with a usable entry so the
// host-socket error paths can log without a nil dereference (this logrus fork
// does not nil-guard Entry methods). Debug records stay silent at the default
// level.
func New(cfg Config, inbound func(frame []byte), le *logrus.Entry) *Stack {
	// Supply the Stack logger used by host socket error paths.
	if le == nil {
		le = logrus.NewEntry(logrus.New())
	}

	// Create the Stack context, default configuration, and connection tables.
	ctx, cancel := context.WithCancel(context.Background())
	cfg = cfg.withDefaults()
	s := &Stack{
		cfg:     cfg,
		inbound: inbound,
		le:      le,
		ctx:     ctx,
		cancel:  cancel,
		udp:     make(map[string]*udpConn),
		tcp:     make(map[string]*tcpConn),
		dialing: make(map[string]struct{}),
	}
	return s
}

// HandleOutbound processes one guest-transmitted Ethernet frame, which the
// caller must not change afterwards. It runs on the guest CPU goroutine, so it
// never waits for the network.
func (s *Stack) HandleOutbound(frame []byte) {
	// Decode the guest Ethernet frame before dispatching its payload.
	packet, err := parseEth(frame)
	if err != nil {
		return
	}

	// Dispatch ARP requests to the gateway address responder.
	if packet.arp != nil {
		s.handleARP(packet)
		return
	}

	// Require an IPv4 payload for transport and echo handling.
	if packet.ipv4 == nil {
		return
	}

	// Dispatch ICMP echo requests to the gateway responder.
	if packet.ipv4.icmp != nil {
		s.handleICMP(packet)
		return
	}

	// Dispatch UDP datagrams to the service or host relay.
	if packet.ipv4.udp != nil {
		s.handleUDP(packet)
		return
	}

	// Dispatch TCP segments to the connection state machine.
	if packet.ipv4.tcp != nil {
		s.handleTCP(packet)
	}
}

// Close tears down all live TCP/UDP host connections.
func (s *Stack) Close() error {
	// Mark the Stack closed and cancel its socket read loops under the lock.
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		return ErrStackClosed
	}
	s.closed = true
	s.cancel()

	// Detach the live UDP and TCP connections before closing their sockets.
	udp := make([]*udpConn, 0, len(s.udp))
	for _, conn := range s.udp {
		udp = append(udp, conn)
	}
	tcp := make([]*tcpConn, 0, len(s.tcp))
	for _, conn := range s.tcp {
		tcp = append(tcp, conn)
	}
	s.udp = make(map[string]*udpConn)
	s.tcp = make(map[string]*tcpConn)
	s.mtx.Unlock()

	// Close the detached host sockets and retain the first failure.
	var ret error
	for _, conn := range udp {
		if err := conn.close(); err != nil && ret == nil {
			ret = err
		}
	}
	for _, conn := range tcp {
		if err := conn.closeHost(); err != nil && ret == nil {
			ret = err
		}
	}
	return ret
}

// handleARP answers requests for the gateway or DNS address with the
// router MAC.
func (s *Stack) handleARP(packet *ethPacket) {
	if packet.arp.oper != 1 || packet.arp.ptype != ethTypeIPv4 {
		return
	}
	if packet.arp.tpa != s.cfg.GatewayIP && packet.arp.tpa != s.cfg.DNSServer {
		return
	}
	s.emit(buildARPReply(packet.src, packet.arp.tpa, packet.arp.spa))
}

// handleICMP replies to pings addressed to the gateway.
func (s *Stack) handleICMP(packet *ethPacket) {
	if packet.ipv4.icmp.typ != 8 || packet.ipv4.dest != s.cfg.GatewayIP {
		return
	}
	icmp := buildICMP(0, packet.ipv4.icmp.code, packet.ipv4.icmp.data)
	ip := buildIPv4(ipProtoICMP, packet.ipv4.dest, packet.ipv4.src, icmp)
	s.emit(buildEth(packet.src, routerMAC, ethTypeIPv4, ip))
}

// handleUDP demultiploys a UDP datagram to DHCP, DNS, or host proxying.
func (s *Stack) handleUDP(packet *ethPacket) {
	udp := packet.ipv4.udp
	if udp.sport == 68 && udp.dport == 67 {
		s.handleDHCP(packet)
		return
	}
	if udp.dport == 53 && packet.ipv4.dest == s.cfg.DNSServer {
		s.handleDNS(packet)
		return
	}
	s.handleUDPHost(packet)
}

// handleDHCP performs the offer/ack exchange that leases the configured
// guest IP address.
func (s *Stack) handleDHCP(packet *ethPacket) {
	// Decode the guest DHCP request before choosing a lease reply.
	req, err := parseDHCP(packet.ipv4.udp.data)
	if err != nil {
		return
	}

	// Recognize discover and request messages from the DHCP options.
	msgType := byte(0)
	for _, option := range req.options {
		if len(option) == 3 && option[0] == 53 {
			msgType = option[2]
		}
	}
	if msgType != 1 && msgType != 3 {
		return
	}

	// Offer the configured lease or acknowledge it with its lease duration.
	replyType := byte(2)
	options := [][]byte{{53, 1, replyType}}
	if msgType == 3 {
		replyType = 5
		options[0] = []byte{53, 1, replyType}
		options = append(options, []byte{51, 4, 8, 0, 0, 0})
	}

	// Advertise the configured subnet, gateway, and DNS service.
	options = append(options,
		append([]byte{1, 4}, s.cfg.Netmask.AsSlice()...),
		append([]byte{3, 4}, s.cfg.GatewayIP.AsSlice()...),
		append([]byte{6, 4}, s.cfg.DNSServer.AsSlice()...),
		append([]byte{54, 4}, s.cfg.GatewayIP.AsSlice()...),
		append([]byte{60, 3}, v86ASCII...),
		[]byte{255, 0},
	)

	// Build and emit the DHCP reply for the requesting guest.
	resp := &dhcpPacket{
		op:      2,
		htype:   1,
		hlen:    6,
		xid:     req.xid,
		yiaddr:  ipToLong(s.cfg.GuestIP),
		siaddr:  ipToLong(s.cfg.GatewayIP),
		giaddr:  ipToLong(s.cfg.GatewayIP),
		chaddr:  req.chaddr,
		options: options,
	}
	udp := buildUDP(s.cfg.GatewayIP, s.cfg.GuestIP, 67, 68, buildDHCP(resp))
	ip := buildIPv4(ipProtoUDP, s.cfg.GatewayIP, s.cfg.GuestIP, udp)
	s.emit(buildEth(packet.src, routerMAC, ethTypeIPv4, ip))
}

// handleDNS starts to answer a DNS query, or drops it when too many run.
func (s *Stack) handleDNS(packet *ethPacket) {
	// Decode the guest DNS query before resolving its questions.
	req, err := parseDNS(packet.ipv4.udp.data)
	if err != nil {
		return
	}

	// Resolve it in the background.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.startLookupLocked(func() { s.resolveDNS(packet, req) })
}

// startLookupLocked runs fn in the background and reports true, or reports false
// when maxLookups run or the Stack is closed.
func (s *Stack) startLookupLocked(fn func()) bool {
	// Take a slot.
	if s.closed || s.lookups >= maxLookups {
		return false
	}
	s.lookups++

	// Return it after the call.
	go func() {
		fn()
		s.mtx.Lock()
		s.lookups--
		s.mtx.Unlock()
	}()
	return true
}

// resolveDNS resolves each A/AAAA question of req through the configured
// resolver and answers the guest.
func (s *Stack) resolveDNS(packet *ethPacket, req *dnsPacket) {
	// Resolve supported DNS questions into address answer records.
	answers := make([][]byte, 0)
	rcode := byte(0)
	for _, q := range req.questions {
		// Require an Internet address question supported by the DNS proxy.
		if q.qclass != 1 || (q.qtype != 1 && q.qtype != 28) {
			continue
		}

		// Resolve the DNS question name through the configured host resolver.
		addrs, err := s.cfg.Resolver.LookupIPAddr(s.ctx, q.name)
		if err != nil {
			rcode = 3
			continue
		}

		// Encode address answers matching the requested DNS record type.
		for _, addr := range addrs {
			if q.qtype == 1 {
				if v4 := addr.IP.To4(); v4 != nil {
					answers = append(answers, buildDNSAnswer(q, v4, 600))
				}
				continue
			}
			if q.qtype == 28 && addr.IP.To4() == nil {
				if v6 := addr.IP.To16(); v6 != nil {
					answers = append(answers, buildDNSAnswer(q, v6, 600))
				}
			}
		}
	}

	// Frame and emit the DNS response to the requesting guest.
	data := buildDNSResponse(req, answers, rcode)
	udp := buildUDP(s.cfg.DNSServer, packet.ipv4.src, 53, packet.ipv4.udp.sport, data)
	ip := buildIPv4(ipProtoUDP, s.cfg.DNSServer, packet.ipv4.src, udp)
	s.emit(buildEth(packet.src, routerMAC, ethTypeIPv4, ip))
}

// handleUDPHost relays guest UDP datagrams to the host over an existing or
// new host socket.
func (s *Stack) handleUDPHost(packet *ethPacket) {
	// Reuse a live UDP relay while checking whether the Stack is closed.
	key := tupleKey(packet.ipv4.src, packet.ipv4.udp.sport, packet.ipv4.dest, packet.ipv4.udp.dport)
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		return
	}
	conn := s.udp[key]
	if conn != nil {
		s.mtx.Unlock()
		conn.write(packet.ipv4.udp.data)
		return
	}
	s.mtx.Unlock()

	// Dial the UDP destination for a new guest flow.
	addr := net.JoinHostPort(packet.ipv4.dest.String(), strconv.Itoa(int(packet.ipv4.udp.dport)))
	host, err := s.cfg.Dialer.DialContext(s.ctx, "udp", addr)
	if err != nil {
		return
	}

	// Register the UDP relay unless shutdown or another relay won the race.
	conn = newUDPConn(s, key, host, packet)
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		err = conn.close()
		if err != nil {
			s.le.WithError(err).Debug("close udp after stack close")
		}
		return
	}
	if existing := s.udp[key]; existing != nil {
		s.mtx.Unlock()
		err = conn.close()
		if err != nil {
			s.le.WithError(err).Debug("close duplicate udp")
		}
		existing.write(packet.ipv4.udp.data)
		return
	}
	s.udp[key] = conn
	s.mtx.Unlock()

	// Start the UDP read loop and forward the first guest datagram.
	conn.start()
	conn.write(packet.ipv4.udp.data)
}

// handleTCP dispatches one TCP segment: a SYN without ACK opens a connection, a
// segment of an unknown flow gets a reset, and a registered flow processes the
// rest.
func (s *Stack) handleTCP(packet *ethPacket) {
	// Open a TCP relay for a guest connection request.
	key := tupleKey(packet.ipv4.src, packet.ipv4.tcp.sport, packet.ipv4.dest, packet.ipv4.tcp.dport)
	if tcpFlag(packet.ipv4.tcp, tcpFlagSYN) && !tcpFlag(packet.ipv4.tcp, tcpFlagACK) {
		s.openTCP(key, packet)
		return
	}

	// Find the established TCP relay or reset an unknown guest flow.
	s.mtx.Lock()
	conn := s.tcp[key]
	s.mtx.Unlock()
	if conn == nil {
		if !tcpFlag(packet.ipv4.tcp, tcpFlagRST) {
			s.sendTCPReset(packet)
		}
		return
	}

	// Process the guest segment through the registered TCP relay.
	conn.process(packet)
}

// openTCP starts to dial the host target for a new connection. It ignores a SYN
// that the guest repeats before it has the answer to the first one.
func (s *Stack) openTCP(key string, packet *ethPacket) {
	// Skip a connection that is open or being opened.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if _, ok := s.dialing[key]; ok {
		return
	}
	if old := s.tcp[key]; old != nil && old.startSeq == packet.ipv4.tcp.seq {
		return
	}

	// Dial in the background.
	if s.startLookupLocked(func() { s.dialTCP(key, packet) }) {
		s.dialing[key] = struct{}{}
	}
}

// dialTCP dials the host target for a new connection and registers it.
func (s *Stack) dialTCP(key string, packet *ethPacket) {
	// Dial the TCP destination or reset the failed guest connection request.
	addr := net.JoinHostPort(packet.ipv4.dest.String(), strconv.Itoa(int(packet.ipv4.tcp.dport)))
	host, err := s.cfg.Dialer.DialContext(s.ctx, "tcp", addr)
	if err != nil {
		s.mtx.Lock()
		delete(s.dialing, key)
		s.mtx.Unlock()
		s.sendTCPReset(packet)
		return
	}

	// Register the TCP relay while checking shutdown and replacing an old flow.
	conn := newTCPConn(s, key, host, packet)
	s.mtx.Lock()
	delete(s.dialing, key)
	if s.closed {
		s.mtx.Unlock()
		err = conn.closeHost()
		if err != nil {
			s.le.WithError(err).Debug("close tcp after stack close")
		}
		return
	}
	if old := s.tcp[key]; old != nil {
		delete(s.tcp, key)
		err = old.closeHost()
		if err != nil {
			s.le.WithError(err).Debug("close replaced tcp")
		}
	}
	s.tcp[key] = conn
	s.mtx.Unlock()

	// Complete the guest TCP handshake and start the host read loop.
	conn.accept()
	conn.start()
}

// sendTCPReset emits a RST segment answering a stray packet.
func (s *Stack) sendTCPReset(packet *ethPacket) {
	// Account for handshake and close flags in the TCP reset sequence numbers.
	bop := packet.ipv4.tcp.ack
	if tcpFlag(packet.ipv4.tcp, tcpFlagFIN) || tcpFlag(packet.ipv4.tcp, tcpFlagSYN) {
		bop++
	}
	ack := packet.ipv4.tcp.seq
	if tcpFlag(packet.ipv4.tcp, tcpFlagSYN) {
		ack++
	}

	// Build the TCP reset flags and reversed connection addresses.
	reply := &tcpPacket{
		sport:   packet.ipv4.tcp.dport,
		dport:   packet.ipv4.tcp.sport,
		seq:     bop,
		ack:     ack,
		flags:   tcpFlagRST,
		winsize: packet.ipv4.tcp.winsize,
	}
	if tcpFlag(packet.ipv4.tcp, tcpFlagSYN) {
		reply.flags |= tcpFlagACK
	}

	// Frame and emit the TCP reset toward the guest.
	tcp := buildTCP(packet.ipv4.dest, packet.ipv4.src, reply, nil, 0)
	ip := buildIPv4(ipProtoTCP, packet.ipv4.dest, packet.ipv4.src, tcp)
	s.emit(buildEth(packet.src, routerMAC, ethTypeIPv4, ip))
}

// sendTCP frames and emits one outbound TCP segment for a connection.
func (s *Stack) sendTCP(conn *tcpConn, tcp *tcpPacket, data []byte, mss uint16) {
	msg := buildTCP(conn.psrc, conn.pdest, tcp, data, mss)
	ip := buildIPv4(ipProtoTCP, conn.psrc, conn.pdest, msg)
	s.emit(buildEth(conn.hdest, conn.hsrc, ethTypeIPv4, ip))
}

// sendUDP frames and emits one outbound UDP datagram for a connection.
func (s *Stack) sendUDP(conn *udpConn, data []byte) {
	udp := buildUDP(conn.psrc, conn.pdest, conn.sport, conn.dport, data)
	ip := buildIPv4(ipProtoUDP, conn.psrc, conn.pdest, udp)
	s.emit(buildEth(conn.hdest, conn.hsrc, ethTypeIPv4, ip))
}

// releaseUDP drops a connection-table entry when still registered.
func (s *Stack) releaseUDP(key string, conn *udpConn) {
	s.mtx.Lock()
	if s.udp[key] == conn {
		delete(s.udp, key)
	}
	s.mtx.Unlock()
}

// releaseTCP drops a connection-table entry when still registered.
func (s *Stack) releaseTCP(key string, conn *tcpConn) {
	s.mtx.Lock()
	if s.tcp[key] == conn {
		delete(s.tcp, key)
	}
	s.mtx.Unlock()
}

// emit hands one guest-inbound frame to the inbound sink when set.
func (s *Stack) emit(frame []byte) {
	if s.inbound == nil {
		return
	}
	s.inbound(frame)
}

// ipToLong renders an IPv4 address as one network-order uint32.
func ipToLong(addr netip.Addr) uint32 {
	return binary.BigEndian.Uint32(addr.AsSlice())
}

// tupleKey builds the connection-tracking map key for a UDP or TCP flow.
func tupleKey(src netip.Addr, sport uint16, dest netip.Addr, dport uint16) string {
	return src.String() + ":" + strconv.Itoa(int(sport)) + ":" + dest.String() + ":" + strconv.Itoa(int(dport))
}
