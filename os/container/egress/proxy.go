package egress

import (
	"bufio"
	"context"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/errors"
)

const (
	// dialTimeout bounds how long the proxy waits for one destination.
	dialTimeout = 30 * time.Second
	// headerTimeout bounds how long a client may take to send its request.
	headerTimeout = 10 * time.Second
	// maxHeaderBytes bounds the size of a client's request.
	maxHeaderBytes = 16 << 10
	// maxConns bounds the open connections of one proxy, which serves one
	// container. Further clients wait in the listener's backlog.
	maxConns = 256
)

// ErrAddressRefused is returned when an allowed name resolves to an address that
// is not public.
var ErrAddressRefused = errors.New("egress: destination address is not public")

// DialFunc opens a TCP connection to address, a host and port.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Proxy answers HTTP CONNECT requests for allowed destinations and refuses every
// other request. It resolves names itself, so a container needs no DNS.
type Proxy struct {
	// allow is the set of destinations the proxy connects to.
	allow Allowlist
	// dial opens the connection to an allowed destination.
	dial DialFunc
}

// NewProxy constructs a proxy for the destinations in allow. A nil dial selects
// DialPublic.
func NewProxy(allow Allowlist, dial DialFunc) *Proxy {
	if dial == nil {
		dial = DialPublic
	}
	return &Proxy{allow: allow, dial: dial}
}

// DialPublic connects to address and refuses to reach the host itself or its
// private networks. It checks the address of the connection being made, so a
// name cannot resolve to one address for the check and another for its use.
func DialPublic(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := net.Dialer{
		Timeout: dialTimeout,
		Control: func(_, resolved string, _ syscall.RawConn) error {
			target, err := netip.ParseAddrPort(resolved)
			if err != nil {
				return err
			}
			if !isPublic(target.Addr()) {
				return errors.Wrap(ErrAddressRefused, target.Addr().String())
			}
			return nil
		},
	}
	return dialer.DialContext(ctx, network, address)
}

// refusedPrefixes are the ranges netip does not classify that are not public or
// that carry an IPv4 address, which could be a private one. They are the special
// ranges of RFC 6890 and the later entries of its IANA registries.
var refusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // this network
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relays
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved

	netip.MustParsePrefix("::/96"),           // IPv4-compatible
	netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local NAT64
	netip.MustParsePrefix("100::/64"),        // discard
	netip.MustParsePrefix("100:0:0:1::/64"),  // dummy
	netip.MustParsePrefix("2001::/23"),       // IETF protocol assignments, with Teredo and ORCHID
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4
	netip.MustParsePrefix("3fff::/20"),       // documentation
	netip.MustParsePrefix("5f00::/16"),       // segment routing
	netip.MustParsePrefix("fec0::/10"),       // site-local
}

// isPublic reports whether addr is a public unicast address.
func isPublic(addr netip.Addr) bool {
	// Classify an IPv4 address the same way in both notations, and an address with
	// a zone as one without, since no prefix contains an address with a zone.
	addr = addr.Unmap().WithZone("")
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}

	// Refuse the remaining special ranges.
	for _, prefix := range refusedPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// Serve answers requests from lis until ctx ends, then closes lis and every open
// tunnel, and returns once they are closed. It serves at most maxConns connections
// at a time, so a container cannot use up the host's sockets and memory.
func (p *Proxy) Serve(ctx context.Context, lis net.Listener) error {
	// Close the listener when ctx ends, and end every connection on return.
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { _ = lis.Close() })
	var conns sync.WaitGroup
	defer func() {
		cancel()
		stop()
		_ = lis.Close()
		conns.Wait()
	}()

	// Serve each connection on its own goroutine.
	slots := make(chan struct{}, maxConns)
	for {
		// Wait for room before accepting the next client.
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		client, err := lis.Accept()
		if ctx.Err() != nil {
			<-slots
			if err == nil {
				_ = client.Close()
			}
			return nil
		}
		if err != nil {
			<-slots
			return err
		}

		// Give the room back when the connection ends.
		conns.Go(func() {
			defer func() { <-slots }()
			p.serveConn(ctx, client)
		})
	}
}

// serveConn reads one CONNECT request from client, opens the tunnel it asks for
// and relays it until either side closes or ctx ends.
func (p *Proxy) serveConn(ctx context.Context, client net.Conn) {
	// Close the client when ctx ends.
	defer client.Close() //nolint:errcheck
	stopClient := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopClient()

	// Read the request within bounds that do not apply to the tunnel.
	if err := client.SetReadDeadline(time.Now().Add(headerTimeout)); err != nil {
		return
	}
	limited := &io.LimitedReader{R: client, N: maxHeaderBytes}
	reader := bufio.NewReader(limited)
	req, err := http.ReadRequest(reader)
	if err != nil {
		return
	}
	if err := client.SetReadDeadline(time.Time{}); err != nil {
		return
	}
	limited.N = math.MaxInt64

	// Refuse everything but a tunnel to an allowed destination.
	if req.Method != http.MethodConnect {
		refuse(client, http.StatusMethodNotAllowed, "this sandbox can only reach HTTPS hosts through CONNECT")
		return
	}
	host, port, err := net.SplitHostPort(req.Host)
	if err != nil {
		refuse(client, http.StatusBadRequest, "CONNECT needs a host and port")
		return
	}
	if !p.allow.Allows(host, port) {
		refuse(client, http.StatusForbidden, "this sandbox's network allowlist does not contain "+destination(host, port))
		return
	}

	// Connect before answering, so the client learns of a failure.
	remote, err := p.dial(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		refuse(client, http.StatusBadGateway, "cannot reach "+destination(host, port))
		return
	}
	defer remote.Close() //nolint:errcheck
	stopRemote := context.AfterFunc(ctx, func() { _ = remote.Close() })
	defer stopRemote()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	// Relay both directions, passing on each side's end of stream.
	var sent sync.WaitGroup
	sent.Go(func() { relay(remote, reader) })
	relay(client, remote)
	sent.Wait()
}

// refuse answers a request with status and reason. The caller closes client.
func refuse(client net.Conn, status int, reason string) {
	resp := &http.Response{
		StatusCode:    status,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"text/plain; charset=utf-8"}},
		Body:          io.NopCloser(strings.NewReader(reason + "\n")),
		ContentLength: int64(len(reason) + 1),
		Close:         true,
	}
	_ = resp.Write(client)
}

// relay copies src to dst, then ends dst's stream so that the peer sees the end
// of src. It closes dst when the copy fails or dst cannot close one direction.
func relay(dst net.Conn, src io.Reader) {
	_, err := io.Copy(dst, src)
	if half, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
		_ = half.CloseWrite()
		return
	}
	_ = dst.Close()
}
