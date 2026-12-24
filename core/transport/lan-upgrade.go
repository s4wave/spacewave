//go:build !js && !tinygo

package transport

import (
	"bufio"
	"context"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/discovery/lan"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/s4wave/spacewave/net/transport/common/dialrace"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	transport_udp "github.com/s4wave/spacewave/net/transport/udp"
	"github.com/sirupsen/logrus"
)

const (
	// lanUpgradeProtocolID exchanges local UDP/QUIC listen candidates over an
	// existing peer link so peers on the same LAN can upgrade to PathLAN.
	lanUpgradeProtocolID = protocol.ID("alpha/lan-upgrade/1")
	// lanUpgradeMaxPayload bounds one candidate exchange message on the wire.
	lanUpgradeMaxPayload = 1024
	// lanUpgradeMaxCandidates bounds the candidate addresses accepted per peer.
	lanUpgradeMaxCandidates = 16
	// lanUpgradeExchangeTimeout bounds the candidate exchange stream.
	lanUpgradeExchangeTimeout = 3 * time.Second
	// lanUpgradeDialTimeout bounds the staggered LAN UDP/QUIC dial attempt.
	lanUpgradeDialTimeout = 3 * time.Second
)

// startLANUpgrade starts one long-lived ephemeral UDP/QUIC listener gated by
// AuthorizeLink. When baseCtrl is non-nil it serves alpha/lan-upgrade/1
// candidate exchange and upgrades baseCtrl peers to PathLAN. When
// enableDiscovery is true and a RendezvousSet is configured, it also runs
// rotating-HMAC mDNS discovery over the same UDP controller without blocking
// SessionTransport readiness.
func (t *SessionTransport) startLANUpgrade(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	baseCtrl *transport_controller.Controller,
	enableDiscovery bool,
) (func(), error) {
	// Bind loopback only in loopback test mode; otherwise listen on all LANs.
	listenAddr := ":0"
	if t.lanUpgradeLoopback {
		listenAddr = "127.0.0.1:0"
	}

	// Construct the UDP/QUIC transport controller gated by AuthorizeLink.
	udpCtrl, err := transport_udp.NewController(t.le, b, &transport_udp.Config{
		TransportPeerId: t.peerID.String(),
		ListenAddr:      listenAddr,
	}, transport_controller.WithPeerAdmission(t.AdmitLink, t.AuthorizeLink))
	if err != nil {
		return nil, err
	}

	// Run the UDP controller until release or parent context cancellation.
	runCtx, cancel := context.WithCancel(ctx)
	t.addLinkController(udpCtrl)
	exited := make(chan error, 1)
	go func() {
		defer t.removeLinkController(udpCtrl)
		err := b.ExecuteController(runCtx, udpCtrl)
		if err != nil && runCtx.Err() == nil {
			le.WithError(err).Warn("lan udp transport stopped")
		}
		exited <- err
	}()

	// Wait for the UDP socket to bind so we know its ephemeral port.
	port, err := awaitUDPListenPort(runCtx, udpCtrl, exited)
	if err != nil {
		cancel()
		return nil, err
	}

	// Stagger every dial to one peer on this UDP socket, whether discovery or
	// the upgrade started it, so the two never link the same peer twice.
	races := dialrace.NewGroup[peer.ID](dialrace.DefaultStagger)

	// Register the candidate exchange handler and base-link watcher when a base
	// transport is present to upgrade from.
	var releaseHandler func()
	if baseCtrl != nil {
		handler := &lanUpgradeStreamHandler{
			t:               t,
			udpPort:         port,
			includeLoopback: t.lanUpgradeLoopback,
		}
		releaseHandler, err = b.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
			dir, ok := di.GetDirective().(link.HandleMountedStream)
			if !ok ||
				dir.HandleMountedStreamProtocolID() != lanUpgradeProtocolID ||
				dir.HandleMountedStreamLocalPeerID() != t.peerID {
				return nil, nil
			}
			return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{handler}), nil)
		}))
		if err != nil {
			cancel()
			return nil, err
		}
		go t.watchLANUpgradePeers(runCtx, le, b, baseCtrl, udpCtrl, races, port)
	}

	// Run rotating-HMAC mDNS discovery over the same long-lived UDP controller
	// in the background so missing multicast never blocks transport readiness.
	if enableDiscovery && t.rendezvousSet != nil {
		lanPort := uint16(port) //nolint:gosec // UDP listen port fits in uint16.
		lanCtrl := lan.NewController(le, t.rendezvousSet, t.peerID, lanPort, udpPeerDialer{ctrl: udpCtrl}, t, races)
		go func() {
			if err := lanCtrl.Execute(runCtx); err != nil && runCtx.Err() == nil {
				le.WithError(err).Warn("lan mdns discovery stopped")
			}
		}()
	}

	// Return a release function that tears down the handler, discovery, and UDP controller.
	return func() {
		if releaseHandler != nil {
			releaseHandler()
		}
		cancel()
	}, nil
}

// awaitUDPListenPort waits for udpCtrl to bind its socket and returns the port.
func awaitUDPListenPort(
	ctx context.Context,
	udpCtrl *transport_controller.Controller,
	exited <-chan error,
) (int, error) {
	// Fetch the constructed transport asynchronously so we can also observe early exit.
	bound := make(chan transport.Transport, 1)
	go func() {
		if tpt, err := udpCtrl.GetTransport(ctx); err == nil {
			bound <- tpt
		}
	}()

	// Extract the bound UDP port once ready, or surface startup failure.
	select {
	case tpt := <-bound:
		addr, ok := tpt.(interface{ LocalAddr() net.Addr })
		if !ok {
			return 0, errors.New("udp transport has no local address")
		}
		udpAddr, ok := addr.LocalAddr().(*net.UDPAddr)
		if !ok || udpAddr.Port <= 0 {
			return 0, errors.Errorf("unexpected udp local address %v", addr.LocalAddr())
		}
		return udpAddr.Port, nil
	case err := <-exited:
		if err == nil {
			err = errors.New("udp transport exited")
		}
		return 0, errors.Wrap(err, "start lan udp transport")
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// watchLANUpgradePeers watches baseCtrl for connected peers and upgrades each
// eligible peer to a PathLAN UDP/QUIC link once per connection lifetime.
func (t *SessionTransport) watchLANUpgradePeers(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	baseCtrl *transport_controller.Controller,
	udpCtrl *transport_controller.Controller,
	races *dialrace.Group[peer.ID],
	udpPort int,
) {
	// Track active per-peer upgrade lifetimes so each base connection attempts once.
	active := make(map[peer.ID]context.CancelFunc)
	defer func() {
		for _, stop := range active {
			stop()
		}
	}()

	// React to baseCtrl link set changes until ctx ends.
	for {
		linked, waitCh := baseCtrl.GetAllLinkedPeerIDsSnapshotWithWait()

		// Cancel upgrade lifetimes for peers that disconnected from baseCtrl.
		for id, stop := range active {
			if _, ok := linked[id]; !ok {
				stop()
				delete(active, id)
			}
		}

		// Start one upgrade attempt for each newly linked peer where we win tie-break.
		for id := range linked {
			if id == t.peerID || t.peerID.String() >= id.String() {
				continue
			}
			if _, ok := active[id]; ok {
				continue
			}
			peerCtx, peerCancel := context.WithCancel(ctx)
			active[id] = peerCancel
			go t.upgradePeerToLAN(peerCtx, le, b, udpCtrl, races, id, udpPort)
		}

		// Wait for the base link set to change or ctx cancellation.
		select {
		case <-ctx.Done():
			return
		case <-waitCh:
		}
	}
}

// upgradePeerToLAN exchanges LAN candidates with remotePeer and dials them via
// udpCtrl, holding the resulting link while ctx stays active.
func (t *SessionTransport) upgradePeerToLAN(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	udpCtrl *transport_controller.Controller,
	races *dialrace.Group[peer.ID],
	remotePeer peer.ID,
	udpPort int,
) {
	// Skip dialing if a UDP link to remotePeer is already mounted.
	if len(udpCtrl.GetPeerLinks(remotePeer)) > 0 {
		return
	}

	// Exchange candidate lists over the existing link with a short timeout.
	remoteAddrs, err := t.exchangeLANCandidates(ctx, b, remotePeer, udpPort)
	if err != nil || len(remoteAddrs) == 0 {
		if err != nil && ctx.Err() == nil {
			le.WithError(err).WithField("remote-peer", remotePeer.String()).Debug("lan upgrade candidate exchange skipped")
		}
		return
	}

	// Dial the remote candidates staggered and keep the first that succeeds.
	addr, ok := dialFirstLANCandidate(ctx, udpPeerDialer{ctrl: udpCtrl}, races, remotePeer, remoteAddrs)
	if !ok {
		le.WithField("remote-peer", remotePeer.String()).Debug("lan quic upgrade unreachable, keeping base link")
		return
	}

	// Hold an EstablishLinkWithPeer reference while the base link stays open.
	hold := directive.NewTypedCallbackHandler[link.MountedLink](
		func(directive.TypedAttachedValue[link.MountedLink]) {}, nil, nil, nil,
	)
	_, ref, err := b.AddDirective(ctx, link.NewEstablishLinkWithPeer(t.peerID, remotePeer), hold)
	if err != nil {
		return
	}
	le.WithField("remote-peer", remotePeer.String()).WithField("addr", addr).Debug("upgraded peer link to lan quic")
	<-ctx.Done()
	ref.Release()
}

// exchangeLANCandidates opens alpha/lan-upgrade/1 to remotePeer, sends local
// candidates, and returns the validated remote candidates.
func (t *SessionTransport) exchangeLANCandidates(
	ctx context.Context,
	b bus.Bus,
	remotePeer peer.ID,
	udpPort int,
) ([]string, error) {
	// Bound the stream open and JSON exchange with a short timeout.
	exchCtx, cancel := context.WithTimeout(ctx, lanUpgradeExchangeTimeout)
	defer cancel()

	// Open the candidate exchange stream over the existing peer link.
	ms, rel, err := link.OpenStreamWithPeerEx(
		exchCtx, b, lanUpgradeProtocolID, t.peerID, remotePeer, 0, stream.OpenOpts{},
	)
	if err != nil {
		return nil, err
	}
	defer rel()
	strm := ms.GetStream()
	stopClose := context.AfterFunc(exchCtx, func() { _ = strm.Close() })
	defer stopClose()
	defer func() { _ = strm.Close() }()

	// Send our local LAN candidates and read the peer's candidates.
	localAddrs := lanUpgradeCandidates(udpPort, t.lanUpgradeLoopback)
	if err := writeLANUpgradeMessage(strm, localAddrs); err != nil {
		return nil, err
	}
	remoteAddrs, err := readLANUpgradeMessage(strm)
	if err != nil {
		return nil, err
	}
	return filterRemoteLANCandidates(remoteAddrs, t.lanUpgradeLoopback), nil
}

// dialFirstLANCandidate dials remoteAddrs through races, which starts them
// dialrace.DefaultStagger apart and cancels the rest once one links, and
// returns the address that linked remotePeer. It returns "" and true when a
// dial outside this call, such as LAN discovery, linked the peer first.
//
// Dialing every candidate at once could link the peer twice: the remote sees
// both sessions arrive from this host's one UDP socket and closes the older.
func dialFirstLANCandidate(
	ctx context.Context,
	d lan.PeerDialer,
	races *dialrace.Group[peer.ID],
	remotePeer peer.ID,
	remoteAddrs []string,
) (string, bool) {
	// Scope all candidate dials to one shared timeout.
	dialCtx, cancel := context.WithTimeout(ctx, lanUpgradeDialTimeout)
	defer cancel()
	winner := make(chan string, 1)
	report := func(addr string) {
		select {
		case winner <- addr:
		default:
		}
	}
	var wg sync.WaitGroup

	// Launch one dial goroutine per validated candidate; each waits its turn.
	for _, addr := range remoteAddrs {
		wg.Add(1)
		go func(cand string) {
			// Wait for this candidate's turn in the peer's dial race.
			defer wg.Done()
			tk, linked := races.Join(dialCtx, remotePeer)
			if tk == nil {
				if linked {
					report("")
				}
				return
			}

			// Dial this candidate and report the outcome to the race.
			lnk, err := d.DialPeerAddr(tk.Context(), remotePeer, cand)
			ok := err == nil && lnk != nil
			tk.Done(ok)
			if ok {
				report(cand)
			}
		}(addr)
	}

	// Wait for either the first successful dial or all attempts to finish.
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case addr := <-winner:
		return addr, true
	case <-done:
		select {
		case addr := <-winner:
			return addr, true
		default:
			return "", false
		}
	}
}

// lanUpgradeStreamHandler answers incoming alpha/lan-upgrade/1 streams from
// link-authorized peers with this host's local UDP/QUIC candidates.
type lanUpgradeStreamHandler struct {
	t               *SessionTransport
	udpPort         int
	includeLoopback bool
}

// HandleMountedStream authorizes the remote peer, reads its candidate list,
// replies with local LAN candidates, and closes the stream.
func (h *lanUpgradeStreamHandler) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	// Always close the exchange stream when done or when the timeout fires.
	strm := ms.GetStream()
	defer func() { _ = strm.Close() }()
	exchCtx, cancel := context.WithTimeout(ctx, lanUpgradeExchangeTimeout)
	defer cancel()
	stopClose := context.AfterFunc(exchCtx, func() { _ = strm.Close() })
	defer stopClose()

	// Gate candidate disclosure on the link rule so unauthorized peers learn nothing.
	remotePeer := ms.GetLink().GetRemotePeer()
	if err := h.t.AdmitLink(exchCtx, remotePeer); err != nil {
		return nil
	}

	// Consume the initiator's bounded message and reply with our local candidates.
	if _, err := readLANUpgradeMessage(strm); err != nil {
		return nil
	}
	localAddrs := lanUpgradeCandidates(h.udpPort, h.includeLoopback)
	_ = writeLANUpgradeMessage(strm, localAddrs)
	return nil
}

// writeLANUpgradeMessage writes one newline-terminated comma-separated candidate list.
func writeLANUpgradeMessage(w io.Writer, addrs []string) error {
	line := strings.Join(addrs, ",") + "\n"
	_, err := io.WriteString(w, line)
	return err
}

// readLANUpgradeMessage reads one bounded newline-terminated candidate list.
func readLANUpgradeMessage(r io.Reader) ([]string, error) {
	// Read one bounded line from the stream.
	br := bufio.NewReader(io.LimitReader(r, lanUpgradeMaxPayload))
	line, err := br.ReadString('\n')
	if err != nil && len(line) == 0 {
		return nil, err
	}

	// Split the trimmed comma-separated address list.
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil, nil
	}
	return strings.Split(trimmed, ","), nil
}

// lanUpgradeCandidates returns this host's private LAN UDP listen addresses for
// udpPort, with IPv4 before IPv6 and container bridge interfaces excluded.
func lanUpgradeCandidates(udpPort int, includeLoopback bool) []string {
	// Handle invalid ports and loopback test mode before scanning interfaces.
	if udpPort <= 0 {
		return nil
	}
	portStr := strconv.Itoa(udpPort)
	if includeLoopback {
		return []string{net.JoinHostPort("127.0.0.1", portStr)}
	}

	// Enumerate active non-loopback, non-container network interfaces.
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var v4, v6 []string
	seen := make(map[string]struct{})
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || isIgnoredLANInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ip := ipFromInterfaceAddr(a)
			if ip == nil || !isLANUpgradeIP(ip) || ip.IsLinkLocalUnicast() {
				continue
			}
			cand := net.JoinHostPort(ip.String(), portStr)
			if _, dup := seen[cand]; dup {
				continue
			}
			seen[cand] = struct{}{}
			if ip.To4() != nil {
				v4 = append(v4, cand)
			} else {
				v6 = append(v6, cand)
			}
		}
	}

	// Combine IPv4 candidates ahead of IPv6 and enforce the candidate cap.
	out := append(v4, v6...)
	if len(out) > lanUpgradeMaxCandidates {
		out = out[:lanUpgradeMaxCandidates]
	}
	return out
}

// filterRemoteLANCandidates validates, deduplicates, and caps remote candidates
// so we only dial private LAN (or loopback in tests) host:port targets.
func filterRemoteLANCandidates(addrs []string, allowLoopback bool) []string {
	out := make([]string, 0, min(len(addrs), lanUpgradeMaxCandidates))
	seen := make(map[string]struct{}, len(addrs))
	for _, raw := range addrs {
		if len(out) >= lanUpgradeMaxCandidates {
			break
		}
		host, portStr, err := net.SplitHostPort(raw)
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			continue
		}
		ip := net.ParseIP(host)
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
			continue
		}
		if !isLANUpgradeIP(ip) && (!allowLoopback || !ip.IsLoopback()) {
			continue
		}
		cand := net.JoinHostPort(ip.String(), portStr)
		if _, dup := seen[cand]; dup {
			continue
		}
		seen[cand] = struct{}{}
		out = append(out, cand)
	}
	return out
}

// isLANUpgradeIP reports whether ip is a private LAN address (RFC 1918 / RFC
// 4193) or RFC 6598 shared CGNAT/overlay address (100.64.0.0/10, used by
// Tailscale and WireGuard meshes).
func isLANUpgradeIP(ip net.IP) bool {
	if ip.IsPrivate() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4[0] == 100 && (ip4[1]&0xc0) == 64
	}
	return false
}

// isIgnoredLANInterface reports whether name belongs to a container or virtual
// bridge interface that peers on the physical LAN cannot route to.
func isIgnoredLANInterface(name string) bool {
	lower := strings.ToLower(name)
	for _, prefix := range []string{"docker", "veth", "br-", "virbr", "cni", "flannel", "podman"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// ipFromInterfaceAddr extracts the IP from an *net.IPNet or *net.IPAddr.
func ipFromInterfaceAddr(addr net.Addr) net.IP {
	switch v := addr.(type) {
	case *net.IPNet:
		return v.IP
	case *net.IPAddr:
		return v.IP
	}
	return nil
}

// _ is a type assertion.
var _ link.MountedStreamHandler = (*lanUpgradeStreamHandler)(nil)
