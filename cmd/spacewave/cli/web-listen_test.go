//go:build !js

package spacewave_cli

import (
	"context"
	"net/http"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
)

// TestWebBridgeLoopbackAndSecurityGuards verifies that --web-listen refuses
// non-loopback binds, rejects cross-origin and unauthenticated requests, and
// accepts valid loopback requests with the minted session token.
func TestWebBridgeLoopbackAndSecurityGuards(t *testing.T) {
	// Non-loopback bind addresses must be rejected before opening a socket.
	if _, err := NewWebBridge(nil, "0.0.0.0:8080", srpc.NewMux()); err == nil {
		t.Fatal("expected 0.0.0.0:8080 to be refused")
	}

	// Start a loopback bridge on an ephemeral port.
	bridge, err := NewWebBridge(nil, "127.0.0.1:0", srpc.NewMux())
	if err != nil {
		t.Fatalf("NewWebBridge: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := bridge.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = bridge.Close() }()

	// Missing token must fail with 401; cross-origin /ws must fail with 403.
	resp, err := http.Get("http://" + bridge.Addr() + "/")
	if err != nil {
		t.Fatalf("GET / without token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	req, err := http.NewRequest(http.MethodGet, "http://"+bridge.Addr()+"/ws?token="+bridge.Token(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://evil.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /ws bad origin: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin /ws, got %d", resp.StatusCode)
	}

	// Valid loopback request with the minted token must return 200 OK.
	resp, err = http.Get(bridge.LaunchURL())
	if err != nil {
		t.Fatalf("GET LaunchURL: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for LaunchURL, got %d", resp.StatusCode)
	}
}
