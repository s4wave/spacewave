package guestbridge_test

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	websocket "github.com/aperturerobotics/go-websocket"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
)

// TestCDPTargetURLAndBounds validates port bounds, loopback confinement, and
// MaxCDPChunkBytes checks.
func TestCDPTargetURLAndBounds(t *testing.T) {
	// Verify default and explicit valid ports in CDPTargetURL.
	got, err := guestbridge.CDPTargetURL(0, "")
	if err != nil || got != "ws://127.0.0.1:9222/devtools/browser" {
		t.Fatalf("CDPTargetURL(0, empty) = %q, %v", got, err)
	}
	got, err = guestbridge.CDPTargetURL(1, "/devtools/page/1")
	if err != nil || got != "ws://127.0.0.1:1/devtools/page/1" {
		t.Fatalf("CDPTargetURL(1) = %q, %v", got, err)
	}
	got, err = guestbridge.CDPTargetURL(65535, "/devtools/browser")
	if err != nil || got != "ws://127.0.0.1:65535/devtools/browser" {
		t.Fatalf("CDPTargetURL(65535) = %q, %v", got, err)
	}
	if _, err := guestbridge.CDPTargetURL(65536, "/devtools/browser"); err == nil {
		t.Fatal("CDPTargetURL(65536) succeeded, want port out-of-range error")
	}
	if _, err := guestbridge.CDPTargetURL(9222, "relative/path"); err == nil {
		t.Fatal("CDPTargetURL(relative/path) succeeded, want leading-slash error")
	}
	for _, badPath := range []string{"\r/devtools/browser", "/devtools/browser\r", "\n/devtools/browser", "/devtools/browser\n", "\t/devtools/browser", "/devtools/browser\t"} {
		if _, err := guestbridge.CDPTargetURL(9222, badPath); err == nil {
			t.Errorf("CDPTargetURL(9222, %q) succeeded, want control-byte error", badPath)
		}
	}

	// Reject non-loopback hosts, invalid/missing ports, userinfo, and bad schemes.
	invalidURLs := []string{
		"",
		"ws://127.0.0.1/devtools/browser",
		"ws://127.0.0.1:/devtools/browser",
		"ws://127.0.0.1:0/devtools/browser",
		"ws://127.0.0.1:65536/devtools/browser",
		"ws://127.0.0.1:abc/devtools/browser",
		"ws://user:pass@127.0.0.1:9222/devtools/browser",
		"ws://10.0.0.1:9222/devtools/browser",
		"http://169.254.169.254:80/latest/meta-data",
		"ftp://127.0.0.1:9222/devtools/browser",
		"ws://127.0.0.1:9222/devtools\nbrowser",
		"\rws://127.0.0.1:9222/devtools/browser",
		"ws://127.0.0.1:9222/devtools/browser\r",
		"\nws://127.0.0.1:9222/devtools/browser",
		"ws://127.0.0.1:9222/devtools/browser\n",
		"\tws://127.0.0.1:9222/devtools/browser",
		"ws://127.0.0.1:9222/devtools/browser\t",
		"\x00ws://127.0.0.1:9222/devtools/browser",
		"ws://127.0.0.1:9222/devtools/browser\x7f",
	}
	for _, raw := range invalidURLs {
		if _, err := guestbridge.ValidateCDPTargetURL(raw); err == nil {
			t.Errorf("ValidateCDPTargetURL(%q) = nil, want error", raw)
		}
	}

	// Accept valid loopback endpoints on IPv4, localhost, and IPv6 loopback.
	validURLs := []string{
		"ws://127.0.0.1:9222/devtools/browser",
		"wss://localhost:65535/devtools/page/1",
		"http://[::1]:9222/json/version",
	}
	for _, raw := range validURLs {
		if _, err := guestbridge.ValidateCDPTargetURL(raw); err != nil {
			t.Errorf("ValidateCDPTargetURL(%q) = %v, want nil", raw, err)
		}
	}

	// Enforce the exact MaxCDPChunkBytes boundary.
	if err := guestbridge.ValidateCDPFramePayload(make([]byte, guestbridge.MaxCDPChunkBytes)); err != nil {
		t.Fatalf("ValidateCDPFramePayload(MaxCDPChunkBytes) = %v, want nil", err)
	}
	if err := guestbridge.ValidateCDPFramePayload(make([]byte, guestbridge.MaxCDPChunkBytes+1)); err == nil {
		t.Fatal("ValidateCDPFramePayload(MaxCDPChunkBytes+1) = nil, want error")
	}
}

// TestGuestTunnelCDPPortAndChunkBounds verifies that TunnelCDP rejects invalid
// ports, non-loopback targets, and oversized chunks at both client and server.
func TestGuestTunnelCDPPortAndChunkBounds(t *testing.T) {
	// Start a loopback WebSocket echo server representing guest Chromium CDP.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cdpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(guestbridge.MaxCDPChunkBytes + 1024)
		for {
			msgType, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if err := conn.Write(r.Context(), msgType, data); err != nil {
				return
			}
		}
	}))
	defer cdpServer.Close()
	_, portText, err := net.SplitHostPort(strings.TrimPrefix(cdpServer.URL, "http://"))
	if err != nil {
		t.Fatalf("split cdp server port: %v", err)
	}
	cdpPort, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		t.Fatalf("parse cdp server port: %v", err)
	}

	// Start a GuestBridge server and count dial attempts to prove invalid OPENs
	// never reach the dialer.
	var dialCount atomic.Int32
	serverConn, clientConn := net.Pipe()
	srv := guest.NewServer([]string{"/bin/sh"}, nil)
	srv.SetUIBackend(&guest.UIBackend{
		Width:  64,
		Height: 48,
		DialCDP: func(ctx context.Context, targetURL string) (guest.CDPConn, error) {
			dialCount.Add(1)
			return guest.DefaultDialCDP(ctx, targetURL)
		},
	})
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		defer serverConn.Close()
		_ = srv.ServeRWC(ctx, serverConn)
	}()
	client, err := guestbridge_host.NewClient(ctx, clientConn)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() {
		_ = client.Close()
		cancel()
		<-srvDone
	}()

	// Open a valid tunnel by port and verify oversized Send is rejected.
	tunnel, err := client.TunnelCDPPort(ctx, uint32(cdpPort), "/devtools/browser/test")
	if err != nil {
		t.Fatalf("TunnelCDPPort(%d): %v", cdpPort, err)
	}
	defer tunnel.Close()
	msg := []byte(`{"id":1,"method":"Browser.getVersion"}`)
	if err := tunnel.Send(msg, false); err != nil {
		t.Fatalf("tunnel.Send: %v", err)
	}
	got, isBin, err := tunnel.Recv()
	if err != nil || isBin || !bytes.Equal(got, msg) {
		t.Fatalf("tunnel.Recv = (%q, %v, %v), want %q", got, isBin, err, msg)
	}
	oversized := make([]byte, guestbridge.MaxCDPChunkBytes+1)
	if err := tunnel.Send(oversized, false); err == nil {
		t.Fatal("tunnel.Send(oversized) = nil, want error")
	}

	// Reject invalid ports on the client and raw server stream without dialing.
	if _, err := client.TunnelCDPPort(ctx, 70000, "/devtools/browser"); err == nil {
		t.Fatal("TunnelCDPPort(70000) = nil, want error")
	}
	rawClient := guestbridge.NewSRPCGuestUIInspectionServiceClient(client.RPCClient())
	rawBadPort, err := rawClient.TunnelCDP(ctx)
	if err != nil {
		t.Fatalf("raw TunnelCDP: %v", err)
	}
	if err := rawBadPort.Send(&guestbridge.CDPFrame{
		Kind:      guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN,
		TargetUrl: "ws://127.0.0.1:0/devtools/browser",
	}); err != nil {
		t.Fatalf("send bad OPEN: %v", err)
	}
	resp, recvErr := rawBadPort.Recv()
	if recvErr == nil && resp.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR {
		t.Fatalf("bad port response = (%v, %v), want ERROR or stream error", resp.GetKind(), recvErr)
	}
	_ = rawBadPort.Close()
	// Reject leading and trailing control bytes directly in Server.TunnelCDP before dialing.
	validURLForCtrl, err := guestbridge.CDPTargetURL(uint32(cdpPort), "/devtools/browser/ctrl")
	if err != nil {
		t.Fatalf("CDPTargetURL(ctrl): %v", err)
	}
	for _, badTarget := range []string{
		"\r" + validURLForCtrl,
		validURLForCtrl + "\r",
		"\n" + validURLForCtrl,
		validURLForCtrl + "\n",
		"\t" + validURLForCtrl,
		validURLForCtrl + "\t",
	} {
		rawBadCtrl, err := rawClient.TunnelCDP(ctx)
		if err != nil {
			t.Fatalf("raw TunnelCDP(ctrl %q): %v", badTarget, err)
		}
		if err := rawBadCtrl.Send(&guestbridge.CDPFrame{
			Kind:      guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN,
			TargetUrl: badTarget,
		}); err != nil {
			t.Fatalf("send control-byte OPEN %q: %v", badTarget, err)
		}
		ctrlResp, ctrlErr := rawBadCtrl.Recv()
		if ctrlErr == nil && ctrlResp.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR {
			t.Fatalf("control-byte target %q got (%v, %v), want ERROR or stream error", badTarget, ctrlResp.GetKind(), ctrlErr)
		}
		_ = rawBadCtrl.Close()
	}
	if gotDials := dialCount.Load(); gotDials != 1 {
		t.Fatalf("dialCount = %d, want 1 (invalid ports and control-byte URLs must not dial)", gotDials)
	}

	// Reject an oversized DATA frame sent directly over a raw StarPC stream.
	rawOversize, err := rawClient.TunnelCDP(ctx)
	if err != nil {
		t.Fatalf("raw TunnelCDP(oversize): %v", err)
	}
	defer rawOversize.Close()
	validURL, err := guestbridge.CDPTargetURL(uint32(cdpPort), "/devtools/browser/raw")
	if err != nil {
		t.Fatalf("CDPTargetURL: %v", err)
	}
	if err := rawOversize.Send(&guestbridge.CDPFrame{
		Kind:      guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN,
		TargetUrl: validURL,
	}); err != nil {
		t.Fatalf("send OPEN: %v", err)
	}
	ready, err := rawOversize.Recv()
	if err != nil || ready.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_READY {
		t.Fatalf("expected READY, got (%v, %v)", ready.GetKind(), err)
	}
	if err := rawOversize.Send(&guestbridge.CDPFrame{
		Kind:    guestbridge.CDPFrameKind_CDP_FRAME_KIND_DATA,
		Payload: oversized,
	}); err == nil {
		frame, recvErr := rawOversize.Recv()
		if recvErr == nil && frame.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR {
			t.Fatalf("raw oversized DATA response = (%v, %v), want ERROR or error", frame.GetKind(), recvErr)
		}
	}
}

// TestDefaultDialCDPRefusesRedirects verifies that DefaultDialCDP refuses 3xx
// redirects on both WebSocket and HTTP CDP dials so a loopback service cannot
// redirect off loopback.
func TestDefaultDialCDPRefusesRedirects(t *testing.T) {
	// Start a redirect target server and a loopback server redirecting to it.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/leaked", http.StatusFound)
	}))
	defer redirectSrv.Close()

	// Refuse WebSocket upgrade redirects without contacting the target.
	wsURL := "ws" + strings.TrimPrefix(redirectSrv.URL, "http") + "/devtools/browser"
	if conn, err := guest.DefaultDialCDP(ctx, wsURL); err == nil {
		_ = conn.Close()
		t.Fatal("DefaultDialCDP(ws redirect) = nil, want redirect refusal")
	}

	// Refuse HTTP CDP discovery redirects without contacting the target.
	httpConn, err := guest.DefaultDialCDP(ctx, redirectSrv.URL+"/json/version")
	if err != nil {
		t.Fatalf("DefaultDialCDP(http): %v", err)
	}
	defer httpConn.Close()
	if err := httpConn.WriteMessage(ctx, nil, false); err == nil {
		t.Fatal("httpCDPConn.WriteMessage(302 redirect) = nil, want redirect refusal")
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target received %d requests, want 0", hits)
	}
}
