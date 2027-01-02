//go:build linux

package wifiaware

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

const (
	// defaultNANDataInterface is the Linux NAN Data Interface (NDI) name.
	defaultNANDataInterface = "nan0"
	// defaultWPACtrlTimeout bounds synchronous wpa_supplicant control commands.
	defaultWPACtrlTimeout = 2 * time.Second

	// Generic netlink controller constants from linux/genetlink.h.
	genlIDCtrl          uint16 = 0x10
	ctrlCmdGetFamily    uint8  = 3
	ctrlAttrFamilyID    uint16 = 1
	ctrlAttrFamilyName  uint16 = 2
	nlAttrTypeMask      uint16 = 0x3fff
	nl80211CmdGetWiphy  uint8  = 1
	nl80211AttrWiphyNam uint16 = 2
	nl80211AttrSuppIf   uint16 = 32
	nl80211IftypeNAN    uint16 = 12
)

// LinuxDriver implements Driver on Linux using nl80211 capability probing and
// wpa_supplicant NAN publish/subscribe + NAN_DATA (nan0) control commands.
type LinuxDriver struct {
	le         *logrus.Entry
	ctrlPath   string
	dataIface  string
	ctrlTimout time.Duration

	mtx     sync.Mutex
	closed  bool
	ctrl    *wpaCtrl
	subs    map[string]func(DiscoveredPeer)
	ndpWait map[string]chan net.HardwareAddr
}

// NewDefaultDriver returns the Linux nl80211 / wpa_supplicant Wi-Fi Aware driver.
func NewDefaultDriver(le *logrus.Entry) Driver {
	return NewLinuxDriver(le, LinuxConfig{})
}

// NewLinuxDriver constructs a Linux Wi-Fi Aware driver with conf.
func NewLinuxDriver(le *logrus.Entry, conf LinuxConfig) *LinuxDriver {
	// Apply default interface name and control timeout when unset.
	dataIface := conf.DataInterface
	if dataIface == "" {
		dataIface = defaultNANDataInterface
	}
	ctrlTimeout := conf.ControlTimeout
	if ctrlTimeout <= 0 {
		ctrlTimeout = defaultWPACtrlTimeout
	}

	// Construct the LinuxDriver state.
	return &LinuxDriver{
		le:         le,
		ctrlPath:   conf.ControlSocketPath,
		dataIface:  dataIface,
		ctrlTimout: ctrlTimeout,
		subs:       make(map[string]func(DiscoveredPeer)),
		ndpWait:    make(map[string]chan net.HardwareAddr),
	}
}

// Available probes nl80211 for NL80211_IFTYPE_NAN support and checks that a
// wpa_supplicant control socket is present. Returns ErrUnsupported immediately
// when either is absent.
func (d *LinuxDriver) Available(ctx context.Context) error {
	// Verify the kernel reports at least one wiphy supporting NL80211_IFTYPE_NAN.
	if _, err := detectNL80211NAN(ctx); err != nil {
		return err
	}

	// Verify a wpa_supplicant control socket is accessible for NAN commands.
	if _, err := d.resolveControlSocket(); err != nil {
		return ErrUnsupported
	}
	return nil
}

// ProbeCapability reports whether Linux nl80211 NAN hardware and
// wpa_supplicant control access are available, with a specific reason when not.
func (d *LinuxDriver) ProbeCapability(ctx context.Context) Capability {
	// Check kernel nl80211 NAN hardware capability first.
	if _, err := detectNL80211NAN(ctx); err != nil {
		if errors.Is(err, ErrUnsupported) {
			return UnsupportedCapabilityForGOOS("linux")
		}
		return Capability{
			Available: false,
			Reason:    AvailabilityReasonProbeFailed,
			Message:   err.Error(),
		}
	}

	// Check whether a wpa_supplicant control socket is accessible.
	if _, err := d.resolveControlSocket(); err != nil {
		return Capability{
			Available: false,
			Reason:    AvailabilityReasonNoSupplicant,
			Message:   "wpa_supplicant NAN control socket is not available on this Linux host.",
		}
	}
	return Capability{
		Available: true,
		Reason:    AvailabilityReasonAvailable,
	}
}

// Start ensures the NAN Data Interface (nan0) has an IPv6 link-local address
// and binds an ephemeral udp6 PacketConn on that interface.
func (d *LinuxDriver) Start(ctx context.Context) (net.PacketConn, error) {
	// Verify hardware support and attach to wpa_supplicant before binding nan0.
	if err := d.Available(ctx); err != nil {
		return nil, err
	}
	ctrl, err := d.ensureCtrl()
	if err != nil {
		return nil, err
	}

	// Locate nan0's IPv6 link-local address, requesting NAN_DATA setup if needed.
	llIP, err := interfaceLinkLocalIPv6(d.dataIface)
	if err != nil {
		if _, cmdErr := ctrl.request(ctx, "NAN_DATA_INTERFACE_CREATE "+d.dataIface); cmdErr != nil {
			d.le.WithError(cmdErr).Debug("wpa_supplicant NAN_DATA_INTERFACE_CREATE failed")
		}
		llIP, err = interfaceLinkLocalIPv6(d.dataIface)
		if err != nil {
			return nil, errors.Wrapf(err, "resolve link-local IPv6 on %s", d.dataIface)
		}
	}

	// Bind an ephemeral udp6 PacketConn on the NAN Data Interface.
	bindAddr := net.JoinHostPort(llIP.String()+"%"+d.dataIface, "0")
	pc, err := net.ListenPacket("udp6", bindAddr)
	if err != nil {
		return nil, errors.Wrapf(err, "bind wifiaware udp6 socket on %s", bindAddr)
	}
	return pc, nil
}

// Publish advertises spec via wpa_supplicant NAN_PUBLISH.
func (d *LinuxDriver) Publish(ctx context.Context, spec ServiceSpec) (func(), error) {
	// Issue NAN_PUBLISH with hex-encoded Service Specific Info.
	ctrl, err := d.ensureCtrl()
	if err != nil {
		return nil, err
	}
	cmd := fmt.Sprintf("NAN_PUBLISH service_name=%s ttl=0", spec.ServiceName)
	if len(spec.ServiceInfo) > 0 {
		cmd += " ssi=" + hex.EncodeToString(spec.ServiceInfo)
	}
	reply, err := ctrl.request(ctx, cmd)
	if err != nil {
		return nil, errors.Wrap(err, "wpa_supplicant NAN_PUBLISH")
	}
	pubID := strings.TrimSpace(reply)
	if pubID == "" || strings.HasPrefix(pubID, "FAIL") {
		return nil, errors.Errorf("wpa_supplicant NAN_PUBLISH rejected: %q", pubID)
	}

	// Return an idempotent cancel function invoking NAN_CANCEL_PUBLISH.
	var once sync.Once
	return func() {
		once.Do(func() {
			cancelCtx, cancel := context.WithTimeout(context.Background(), d.ctrlTimout)
			defer cancel()
			_, _ = ctrl.request(cancelCtx, "NAN_CANCEL_PUBLISH publish_id="+pubID)
		})
	}, nil
}

// Subscribe listens for serviceName via wpa_supplicant NAN_SUBSCRIBE and
// dispatches NAN-DISCOVERY-RESULT events to onMatch.
func (d *LinuxDriver) Subscribe(ctx context.Context, serviceName string, onMatch func(DiscoveredPeer)) (func(), error) {
	// Issue NAN_SUBSCRIBE on the control socket.
	ctrl, err := d.ensureCtrl()
	if err != nil {
		return nil, err
	}
	reply, err := ctrl.request(ctx, fmt.Sprintf("NAN_SUBSCRIBE service_name=%s active=1 ttl=0", serviceName))
	if err != nil {
		return nil, errors.Wrap(err, "wpa_supplicant NAN_SUBSCRIBE")
	}
	subID := strings.TrimSpace(reply)
	if subID == "" || strings.HasPrefix(subID, "FAIL") {
		return nil, errors.Errorf("wpa_supplicant NAN_SUBSCRIBE rejected: %q", subID)
	}

	// Register the match callback keyed by subscribe_id.
	d.mtx.Lock()
	d.subs[subID] = onMatch
	d.mtx.Unlock()

	// Return an idempotent cancel function invoking NAN_CANCEL_SUBSCRIBE.
	var once sync.Once
	return func() {
		once.Do(func() {
			// Unregister the callback and send NAN_CANCEL_SUBSCRIBE to wpa_supplicant.
			d.mtx.Lock()
			delete(d.subs, subID)
			d.mtx.Unlock()
			cancelCtx, cancel := context.WithTimeout(context.Background(), d.ctrlTimout)
			defer cancel()
			_, _ = ctrl.request(cancelCtx, "NAN_CANCEL_SUBSCRIBE subscribe_id="+subID)
		})
	}, nil
}

// OpenDataPath initiates a NAN Data Path (NAN_NDP_REQUEST) to peerHandle on
// nan0 and returns the peer's IPv6 link-local address.
func (d *LinuxDriver) OpenDataPath(ctx context.Context, peerHandle string) (net.Addr, error) {
	// Attach to wpa_supplicant and register an NDP completion waiter.
	ctrl, err := d.ensureCtrl()
	if err != nil {
		return nil, err
	}
	waitCh := make(chan net.HardwareAddr, 1)
	normHandle := strings.ToLower(strings.TrimSpace(peerHandle))
	d.mtx.Lock()
	d.ndpWait[normHandle] = waitCh
	d.mtx.Unlock()
	defer func() {
		d.mtx.Lock()
		delete(d.ndpWait, normHandle)
		d.mtx.Unlock()
	}()

	// Issue NAN_NDP_REQUEST for the target peer handle on the NAN data interface.
	cmd := fmt.Sprintf("NAN_NDP_REQUEST peer_addr=%s ndi=%s", normHandle, d.dataIface)
	reply, err := ctrl.request(ctx, cmd)
	if err != nil {
		return nil, errors.Wrap(err, "wpa_supplicant NAN_NDP_REQUEST")
	}
	if strings.HasPrefix(strings.TrimSpace(reply), "FAIL") {
		return nil, errors.Errorf("wpa_supplicant NAN_NDP_REQUEST failed: %q", strings.TrimSpace(reply))
	}

	// Wait for NAN-NDP-CONNECTED or derive the peer's EUI-64 link-local address.
	select {
	case mac := <-waitCh:
		return &net.UDPAddr{IP: eui64LinkLocal(mac), Port: 0, Zone: d.dataIface}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ResolveAddr parses a Linux IPv6 link-local UDP address string.
func (d *LinuxDriver) ResolveAddr(addr string) (net.Addr, error) {
	return net.ResolveUDPAddr("udp6", addr)
}

// Close detaches and closes the wpa_supplicant control connection.
func (d *LinuxDriver) Close() error {
	// Mark closed and detach active maps and control handle under the lock.
	d.mtx.Lock()
	d.closed = true
	ctrl := d.ctrl
	d.ctrl = nil
	clear(d.subs)
	clear(d.ndpWait)
	d.mtx.Unlock()

	// Close the wpa_supplicant control socket outside the lock.
	if ctrl != nil {
		return ctrl.close()
	}
	return nil
}

// ensureCtrl lazily attaches to the wpa_supplicant control socket and starts
// dispatching asynchronous NAN events.
func (d *LinuxDriver) ensureCtrl() (*wpaCtrl, error) {
	// Return the existing control socket if already attached.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if d.closed {
		return nil, net.ErrClosed
	}
	if d.ctrl != nil {
		return d.ctrl, nil
	}

	// Resolve and attach to the wpa_supplicant UNIX datagram socket.
	sockPath, err := d.resolveControlSocket()
	if err != nil {
		return nil, ErrUnsupported
	}
	ctrl, err := dialWPACtrl(sockPath, d.ctrlTimout, d.handleWPAEvent)
	if err != nil {
		return nil, errors.Wrap(err, "attach wpa_supplicant control socket")
	}
	d.ctrl = ctrl
	return ctrl, nil
}

// resolveControlSocket locates the wpa_supplicant UNIX datagram socket.
func (d *LinuxDriver) resolveControlSocket() (string, error) {
	// Honor an explicitly configured socket path when present.
	if d.ctrlPath != "" {
		if _, err := os.Stat(d.ctrlPath); err != nil {
			return "", err
		}
		return d.ctrlPath, nil
	}

	// Probe standard Linux runtime directories for a wpa_supplicant socket.
	for _, dir := range []string{"/var/run/wpa_supplicant", "/run/wpa_supplicant"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "global") {
				continue
			}
			return filepath.Join(dir, entry.Name()), nil
		}
	}
	return "", ErrUnsupported
}

// handleWPAEvent parses asynchronous NAN-DISCOVERY-RESULT and NAN-NDP-CONNECTED
// events delivered by wpa_supplicant.
func (d *LinuxDriver) handleWPAEvent(line string) {
	// Strip optional syslog priority prefix such as "<3>".
	if strings.HasPrefix(line, "<") {
		if idx := strings.Index(line, ">"); idx >= 0 {
			line = line[idx+1:]
		}
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}

	// Dispatch discovery and NDP events to registered callbacks/waiters.
	switch fields[0] {
	case "NAN-DISCOVERY-RESULT":
		kv := parseKVFields(fields[1:])
		subID := kv["subscribe_id"]
		peerAddr := strings.ToLower(kv["peer_addr"])
		ssi, err := hex.DecodeString(kv["ssi"])
		if err != nil || peerAddr == "" {
			return
		}
		d.mtx.Lock()
		cb := d.subs[subID]
		d.mtx.Unlock()
		if cb != nil {
			cb(DiscoveredPeer{
				ServiceName: ServiceName,
				PeerHandle:  peerAddr,
				ServiceInfo: ssi,
			})
		}
	case "NAN-NDP-CONNECTED":
		kv := parseKVFields(fields[1:])
		peerAddr := strings.ToLower(kv["peer_addr"])
		ndiAddr := kv["peer_ndi"]
		if ndiAddr == "" {
			ndiAddr = peerAddr
		}
		mac, err := net.ParseMAC(ndiAddr)
		if err != nil {
			return
		}
		d.mtx.Lock()
		ch := d.ndpWait[peerAddr]
		d.mtx.Unlock()
		if ch != nil {
			select {
			case ch <- mac:
			default:
			}
		}
	}
}

// parseKVFields parses space-separated key=value tokens from wpa_supplicant events.
func parseKVFields(fields []string) map[string]string {
	out := make(map[string]string, len(fields))
	for _, f := range fields {
		if k, v, ok := strings.Cut(f, "="); ok {
			out[k] = v
		}
	}
	return out
}

// interfaceLinkLocalIPv6 returns the first IPv6 link-local unicast address on
// interface ifaceName.
func interfaceLinkLocalIPv6(ifaceName string) (net.IP, error) {
	// Look up the network interface and its assigned addresses.
	iface, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return nil, err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, err
	}

	// Return the first IPv6 link-local unicast address.
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ipNet.IP.To4() == nil && ipNet.IP.IsLinkLocalUnicast() {
			return ipNet.IP, nil
		}
	}
	return nil, errors.Errorf("no IPv6 link-local address on %s", ifaceName)
}

// eui64LinkLocal derives an RFC 4291 modified EUI-64 IPv6 link-local address
// from a 6-byte MAC address.
func eui64LinkLocal(mac net.HardwareAddr) net.IP {
	// Populate the fe80::/64 prefix and modified EUI-64 interface identifier.
	ip := make(net.IP, net.IPv6len)
	ip[0] = 0xfe
	ip[1] = 0x80
	if len(mac) >= 6 {
		ip[8] = mac[0] ^ 0x02
		ip[9] = mac[1]
		ip[10] = mac[2]
		ip[11] = 0xff
		ip[12] = 0xfe
		ip[13] = mac[3]
		ip[14] = mac[4]
		ip[15] = mac[5]
	}
	return ip
}

// detectNL80211NAN queries the Linux kernel via NETLINK_GENERIC for an nl80211
// wiphy advertising NL80211_IFTYPE_NAN. Returns the wiphy name or ErrUnsupported.
func detectNL80211NAN(ctx context.Context) (string, error) {
	// Open and bind a NETLINK_GENERIC socket.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_GENERIC)
	if err != nil {
		return "", ErrUnsupported
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return "", ErrUnsupported
	}
	tv := unix.NsecToTimeval(int64(2 * time.Second))
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)

	// Resolve the nl80211 generic netlink family ID.
	familyID, err := queryNL80211FamilyID(fd)
	if err != nil {
		return "", ErrUnsupported
	}

	// Dump all nl80211 wiphys and inspect NL80211_ATTR_SUPPORTED_IFTYPES.
	req := buildGenlMsg(familyID, unix.NLM_F_REQUEST|unix.NLM_F_DUMP, 2, nl80211CmdGetWiphy, nil)
	if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return "", ErrUnsupported
	}
	buf := make([]byte, 32768)
	for {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil || n <= 0 {
			return "", ErrUnsupported
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return "", ErrUnsupported
		}
		for _, m := range msgs {
			if m.Header.Type == unix.NLMSG_DONE {
				return "", ErrUnsupported
			}
			if m.Header.Type == unix.NLMSG_ERROR {
				return "", ErrUnsupported
			}
			if wiphy, ok := parseWiphySupportsNAN(m.Data); ok {
				return wiphy, nil
			}
		}
	}
}

// queryNL80211FamilyID sends CTRL_CMD_GETFAMILY for "nl80211" and returns its ID.
func queryNL80211FamilyID(fd int) (uint16, error) {
	// Build and send the CTRL_CMD_GETFAMILY request.
	attr := buildNLAttr(ctrlAttrFamilyName, append([]byte("nl80211"), 0))
	req := buildGenlMsg(genlIDCtrl, unix.NLM_F_REQUEST|unix.NLM_F_ACK, 1, ctrlCmdGetFamily, attr)
	if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return 0, err
	}

	// Read the response and parse CTRL_ATTR_FAMILY_ID.
	buf := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil || n <= 0 {
		return 0, ErrUnsupported
	}
	msgs, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return 0, err
	}
	for _, m := range msgs {
		if m.Header.Type == unix.NLMSG_ERROR {
			return 0, ErrUnsupported
		}
		if id, ok := parseGenlFamilyID(m.Data); ok {
			return id, nil
		}
	}
	return 0, ErrUnsupported
}

// buildGenlMsg serializes a Generic Netlink message with one nlmsghdr + genlmsghdr.
func buildGenlMsg(msgType, flags uint16, seq uint32, cmd uint8, attrs []byte) []byte {
	// Write the outer Netlink message header.
	totalLen := unix.NLMSG_HDRLEN + 4 + len(attrs)
	buf := make([]byte, totalLen)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(totalLen)) //nolint:gosec // small fixed message fits uint32.
	binary.LittleEndian.PutUint16(buf[4:6], msgType)
	binary.LittleEndian.PutUint16(buf[6:8], flags)
	binary.LittleEndian.PutUint32(buf[8:12], seq)

	// Write the Generic Netlink header and trailing attributes.
	buf[unix.NLMSG_HDRLEN] = cmd
	buf[unix.NLMSG_HDRLEN+1] = 1 // genl version
	copy(buf[unix.NLMSG_HDRLEN+4:], attrs)
	return buf
}

// buildNLAttr serializes one 4-byte-aligned Netlink attribute.
func buildNLAttr(attrType uint16, val []byte) []byte {
	// Encode attribute length, type, and 4-byte-aligned payload.
	nlaLen := 4 + len(val)
	aligned := (nlaLen + 3) &^ 3
	buf := make([]byte, aligned)
	binary.LittleEndian.PutUint16(buf[0:2], uint16(nlaLen)) //nolint:gosec // small attribute fits uint16.
	binary.LittleEndian.PutUint16(buf[2:4], attrType)
	copy(buf[4:], val)
	return buf
}

// parseGenlFamilyID extracts CTRL_ATTR_FAMILY_ID from a genlmsghdr payload.
func parseGenlFamilyID(data []byte) (uint16, bool) {
	// Require a 4-byte genlmsghdr before walking Netlink attributes.
	if len(data) < 4 {
		return 0, false
	}

	// Scan attributes for CTRL_ATTR_FAMILY_ID.
	var familyID uint16
	var found bool
	walkNLAttrs(data[4:], func(attrType uint16, val []byte) {
		if attrType == ctrlAttrFamilyID && len(val) >= 2 {
			familyID = binary.LittleEndian.Uint16(val[:2])
			found = true
		}
	})
	return familyID, found
}

// parseWiphySupportsNAN inspects an NL80211_CMD_NEW_WIPHY payload and reports
// whether NL80211_ATTR_SUPPORTED_IFTYPES includes NL80211_IFTYPE_NAN.
func parseWiphySupportsNAN(data []byte) (string, bool) {
	// Require a 4-byte genlmsghdr before walking wiphy attributes.
	if len(data) < 4 {
		return "", false
	}

	// Scan wiphy attributes for the name and NL80211_IFTYPE_NAN capability.
	var wiphyName string
	var supportsNAN bool
	walkNLAttrs(data[4:], func(attrType uint16, val []byte) {
		switch attrType {
		case nl80211AttrWiphyNam:
			wiphyName = string(bytes.TrimRight(val, "\x00"))
		case nl80211AttrSuppIf:
			walkNLAttrs(val, func(iftype uint16, _ []byte) {
				if iftype == nl80211IftypeNAN {
					supportsNAN = true
				}
			})
		}
	})
	return wiphyName, supportsNAN
}

// walkNLAttrs iterates 4-byte-aligned Netlink attributes in buf.
func walkNLAttrs(buf []byte, fn func(attrType uint16, val []byte)) {
	for len(buf) >= 4 {
		nlaLen := int(binary.LittleEndian.Uint16(buf[0:2]))
		attrType := binary.LittleEndian.Uint16(buf[2:4]) & nlAttrTypeMask
		if nlaLen < 4 || nlaLen > len(buf) {
			return
		}
		fn(attrType, buf[4:nlaLen])
		step := (nlaLen + 3) &^ 3
		if step > len(buf) {
			return
		}
		buf = buf[step:]
	}
}

// wpaCtrl manages a UNIX datagram control socket connection to wpa_supplicant.
type wpaCtrl struct {
	conn       *net.UnixConn
	localPath  string
	remoteAddr *net.UnixAddr
	timeout    time.Duration
	onEvent    func(string)

	// cmdMtx serializes requests and guards unanswered.
	cmdMtx sync.Mutex
	// unanswered is set while the reply to an abandoned request may still
	// arrive.
	unanswered bool
	// replyCh receives command replies from readLoop.
	replyCh chan string

	stopOnce sync.Once
	stopCh   chan struct{}
}

// dialWPACtrl binds a temporary local UNIX datagram socket, connects to
// remotePath, attaches for asynchronous events, and starts the reader loop.
func dialWPACtrl(remotePath string, timeout time.Duration, onEvent func(string)) (*wpaCtrl, error) {
	// Bind a unique local UNIX datagram socket for replies and events.
	localPath := filepath.Join(os.TempDir(), "sw-wpa-"+strconv.Itoa(os.Getpid())+"-"+strconv.FormatInt(time.Now().UnixNano(), 10))
	localAddr := &net.UnixAddr{Name: localPath, Net: "unixgram"}
	remoteAddr := &net.UnixAddr{Name: remotePath, Net: "unixgram"}
	conn, err := net.ListenUnixgram("unixgram", localAddr)
	if err != nil {
		return nil, err
	}
	ctrl := &wpaCtrl{
		conn:       conn,
		localPath:  localPath,
		remoteAddr: remoteAddr,
		timeout:    timeout,
		onEvent:    onEvent,
		replyCh:    make(chan string, 4),
		stopCh:     make(chan struct{}),
	}
	go ctrl.readLoop()

	// Attach for unsolicited NAN events.
	attachCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if _, err := ctrl.request(attachCtx, "ATTACH"); err != nil {
		_ = ctrl.close()
		return nil, err
	}
	return ctrl, nil
}

// readLoop routes unsolicited "<N>..." events to onEvent and command replies to replyCh.
func (c *wpaCtrl) readLoop() {
	buf := make([]byte, 4096)
	for {
		n, _, err := c.conn.ReadFromUnix(buf)
		if err != nil {
			return
		}
		msg := strings.TrimRight(string(buf[:n]), "\r\n")
		if strings.HasPrefix(msg, "<") {
			if c.onEvent != nil {
				c.onEvent(msg)
			}
			continue
		}
		select {
		case c.replyCh <- msg:
		case <-c.stopCh:
			return
		}
	}
}

// request sends one synchronous command to wpa_supplicant and waits for its reply.
func (c *wpaCtrl) request(ctx context.Context, cmd string) (string, error) {
	// Serialize requests so each reply matches its command.
	c.cmdMtx.Lock()
	defer c.cmdMtx.Unlock()
	timer := time.NewTimer(c.timeout)
	defer timer.Stop()

	// Discard the late reply to a request whose caller gave up. Replies carry no
	// ID, so it would answer this command instead. One that does not arrive
	// within the timeout counts as lost.
	if c.unanswered {
		_, err := c.awaitReply(ctx, timer.C)
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			return "", err
		}
		c.unanswered = false
		timer.Reset(c.timeout)
	}

	// Send the command and wait for its reply.
	if _, err := c.conn.WriteToUnix([]byte(cmd), c.remoteAddr); err != nil {
		return "", err
	}
	reply, err := c.awaitReply(ctx, timer.C)
	c.unanswered = err != nil
	return reply, err
}

// awaitReply returns the next command reply, or os.ErrDeadlineExceeded when
// timeout fires first.
func (c *wpaCtrl) awaitReply(ctx context.Context, timeout <-chan time.Time) (string, error) {
	select {
	case reply := <-c.replyCh:
		return reply, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-c.stopCh:
		return "", net.ErrClosed
	case <-timeout:
		return "", os.ErrDeadlineExceeded
	}
}

// close detaches from wpa_supplicant, closes the socket, and removes localPath.
func (c *wpaCtrl) close() error {
	var closeErr error
	c.stopOnce.Do(func() {
		_, _ = c.conn.WriteToUnix([]byte("DETACH"), c.remoteAddr)
		close(c.stopCh)
		closeErr = c.conn.Close()
		_ = os.Remove(c.localPath)
	})
	return closeErr
}

var (
	// _ is a type assertion.
	_ Driver = (*LinuxDriver)(nil)
	// _ is a type assertion.
	_ CapabilityProber = (*LinuxDriver)(nil)
)
