package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

// startProxy serves a proxy for entries on a loopback listener and returns its
// URL. The proxy connects every allowed destination to upstream.
func startProxy(t *testing.T, entries []string, upstream string) *url.URL {
	// Serve until the test ends.
	t.Helper()
	allow, err := ParseAllowlist(entries)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxy := NewProxy(allow, func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, upstream)
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- proxy.Serve(ctx, lis) }()

	// Check that the proxy ends cleanly with its context.
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return &url.URL{Scheme: "http", Host: lis.Addr().String()}
}

// TestProxyReachesOnlyAllowedHosts checks that a client reaches a listed host
// and is refused another host, another port and a request without a tunnel.
func TestProxyReachesOnlyAllowedHosts(t *testing.T) {
	// Stand in for a registry behind the proxy.
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(rw, "module")
	}))
	defer upstream.Close()
	proxyURL := startProxy(t, []string{"Registry.example"}, upstream.Listener.Addr().String())
	client := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test server's own certificate
	}}
	defer client.CloseIdleConnections()

	// Read from the listed host.
	resp, err := client.Get("https://registry.example/x")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "module" {
		t.Fatalf("body = %q, %v", body, err)
	}

	// Refuse what the list does not hold.
	for _, target := range []string{"https://other.example/", "https://registry.example:8443/", "https://sub.registry.example/"} {
		if resp, err := client.Get(target); err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s was reachable", target)
		}
	}
	resp, err = client.Get("http://registry.example/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("plain request status = %d", resp.StatusCode)
	}
}

// TestProxyEndsOpenTunnels checks that Serve closes an idle tunnel when its
// context ends.
func TestProxyEndsOpenTunnels(t *testing.T) {
	// Accept a connection and keep it open.
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close() //nolint:errcheck
	allow, err := ParseAllowlist([]string{"registry.example"})
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxy := NewProxy(allow, func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, upstream.Addr().String())
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- proxy.Serve(ctx, lis) }()

	// Open the tunnel.
	conn, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck
	if _, err := io.WriteString(conn, "CONNECT registry.example:443 HTTP/1.1\r\nHost: registry.example:443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	// End the proxy and read the end of the tunnel.
	cancel()
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("tunnel read = %v, want its end", err)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// pipeListener accepts the connections a test sends it.
type pipeListener struct {
	// conns carries each connection to Accept.
	conns chan net.Conn
	// closed ends Accept.
	closed context.Context
	// close closes the listener.
	close context.CancelFunc
}

// Accept returns the next connection.
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed.Done():
		return nil, net.ErrClosed
	}
}

// Close ends Accept.
func (l *pipeListener) Close() error {
	l.close()
	return nil
}

// Addr returns an address without meaning.
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

// TestProxyBoundsConnections checks that the proxy leaves a client waiting while
// maxConns others are open, accepts it once one of them closes, and still ends
// with its context when it is full.
func TestProxyBoundsConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Serve a listener that hands over one connection at a time.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		closed, closeListener := context.WithCancel(context.Background())
		lis := &pipeListener{conns: make(chan net.Conn), closed: closed, close: closeListener}
		done := make(chan error, 1)
		go func() { done <- NewProxy(nil, nil).Serve(ctx, lis) }()

		// Fill the proxy with clients that send nothing.
		clients := make([]net.Conn, maxConns)
		for i := range clients {
			client, server := net.Pipe()
			defer client.Close() //nolint:errcheck
			clients[i] = client
			lis.conns <- server
		}

		// Offer one more, which must wait.
		client, server := net.Pipe()
		defer client.Close() //nolint:errcheck
		synctest.Wait()
		select {
		case lis.conns <- server:
			t.Fatal("the proxy accepted more than its limit")
		default:
		}

		// Close one client to make room for it.
		_ = clients[0].Close()
		synctest.Wait()
		select {
		case lis.conns <- server:
		default:
			t.Fatal("the proxy accepted no client after another left")
		}

		// End the full proxy.
		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// TestDialPublicRefusesHostNetworks checks that no name or notation reaches the
// host or a private network.
func TestDialPublicRefusesHostNetworks(t *testing.T) {
	// Refuse a listener that does exist.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close() //nolint:errcheck
	if conn, err := DialPublic(t.Context(), "tcp", lis.Addr().String()); !errors.Is(err, ErrAddressRefused) {
		if err == nil {
			_ = conn.Close()
		}
		t.Errorf("dial loopback = %v", err)
	}

	// Classify the special ranges and some public addresses.
	for addr, want := range map[string]bool{
		"10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "0.0.0.0": false, "0.1.2.3": false, "224.0.0.1": false, "255.255.255.255": false,
		"::1": false, "::": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false,
		"::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false,
		"192.0.0.1": false, "192.0.2.1": false, "192.88.99.1": false, "198.18.0.1": false,
		"198.51.100.1": false, "203.0.113.1": false, "::10.0.0.1": false, "::ffff:0:10.0.0.1": false,
		"64:ff9b:1::1": false, "100::1": false, "100:0:0:1::1": false, "2001::1": false,
		"2001:2::1": false, "2001:20::1": false, "2001:db8::1": false, "3fff::1": false, "5f00::1": false,
		"fec0::1": false, "64:ff9b::a00:1%eth0": false,
		"142.250.1.1": true, "192.0.1.1": true, "2606:4700::1": true, "2001:200::1": true, "2001:4860:4860::8888": true,
	} {
		if got := isPublic(netip.MustParseAddr(addr)); got != want {
			t.Errorf("isPublic(%s) = %v", addr, got)
		}
	}
}

// TestParseAllowlist checks which entries a list accepts.
func TestParseAllowlist(t *testing.T) {
	// Accept names with and without a port.
	allow, err := ParseAllowlist([]string{"proxy.golang.org", "crates.io:8443"})
	if err != nil {
		t.Fatal(err)
	}
	if !allow.Allows("PROXY.golang.org.", "443") || !allow.Allows("crates.io", "8443") || allow.Allows("crates.io", "443") {
		t.Errorf("allowlist = %v", allow)
	}

	// Refuse addresses, URLs, patterns and invalid ports.
	for _, entry := range []string{"", "10.0.0.1", "[::1]:443", "https://crates.io", "*.crates.io", "crates.io:0", "crates.io:x", "crates.io:70000", "a..b", "-a.b"} {
		if _, err := ParseAllowlist([]string{entry}); err == nil {
			t.Errorf("entry %q was accepted", entry)
		}
	}
	if _, err := ParseAllowlist(nil); err == nil {
		t.Error("an empty list was accepted")
	}
}
