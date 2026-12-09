package guestbridge_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	websocket "github.com/aperturerobotics/go-websocket"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
	"github.com/s4wave/spacewave/os/guestbridge/host"
)

// TestParseAddress verifies unix and vsock URI parsing and invalid input
// rejection.
func TestParseAddress(t *testing.T) {
	// Parse valid Unix socket and virtio-vsock addresses.
	unixAddr, err := guestbridge.ParseAddress("unix:///tmp/test-gb.sock")
	if err != nil {
		t.Fatalf("ParseAddress(unix): %v", err)
	}
	if unixAddr.Kind != guestbridge.TransportUnix || unixAddr.SocketPath != "/tmp/test-gb.sock" {
		t.Fatalf("unexpected unix addr: %+v", unixAddr)
	}
	if unixAddr.String() != "unix:///tmp/test-gb.sock" {
		t.Fatalf("unix addr String() = %q", unixAddr.String())
	}

	vsockAddr, err := guestbridge.ParseAddress("vsock://142:4242")
	if err != nil {
		t.Fatalf("ParseAddress(vsock): %v", err)
	}
	if vsockAddr.Kind != guestbridge.TransportVsock || vsockAddr.CID != 142 || vsockAddr.Port != 4242 {
		t.Fatalf("unexpected vsock addr: %+v", vsockAddr)
	}
	if vsockAddr.String() != "vsock://142:4242" {
		t.Fatalf("vsock addr String() = %q", vsockAddr.String())
	}

	// Reject malformed addresses.
	for _, raw := range []string{"", "tcp://127.0.0.1:4242", "unix://", "vsock://142", "vsock://142:0"} {
		if _, err := guestbridge.ParseAddress(raw); err == nil {
			t.Fatalf("expected ParseAddress(%q) to fail", raw)
		}
	}
}

// TestGuestBridgePersistentMuxedEndToEnd proves Ping, Exec, interactive PTY
// AttachTerminal, and single-Space ForwardSpaceRPC all multiplex over ONE
// persistent Unix socket connection with zero SSH and zero host keys in guest
// context.
func TestGuestBridgePersistentMuxedEndToEnd(t *testing.T) {
	// Start a guest.Server bound to one designated throwaway Space.
	ctx := t.Context()
	sockDir, err := os.MkdirTemp("/tmp", "sw-gb-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "gb.sock")
	addr := &guestbridge.Address{
		Kind:       guestbridge.TransportUnix,
		SocketPath: sockPath,
	}
	ln, err := addr.Listen()
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer ln.Close()

	var forwardedCalls int
	scope := guestbridge.NewSpaceScope(
		"space-throwaway-1",
		[]string{"s4wave.world.WorldService"},
		func(_ context.Context, serviceID, methodID string, payload []byte) ([]byte, error) {
			forwardedCalls++
			return append([]byte(serviceID+"/"+methodID+":"), payload...), nil
		},
	)
	srv := guest.NewServer([]string{"/bin/sh"}, scope)
	srvCtx, cancelSrv := context.WithCancel(ctx)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.ServeListener(srvCtx, ln)
	}()
	defer func() {
		cancelSrv()
		_ = ln.Close()
		<-srvDone
	}()

	// Dial ONE persistent muxed host.Client and reuse it across all four RPCs.
	client, err := host.DialUnix(ctx, sockPath)
	if err != nil {
		t.Fatalf("DialUnix: %v", err)
	}
	defer client.Close()

	// 1. Verify Ping reports protocol version, PID, and active capabilities.
	pingResp, err := client.Ping(ctx, "nonce-123")
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if pingResp.GetNonce() != "nonce-123" || pingResp.GetProtocolVersion() != guestbridge.ProtocolVersion || pingResp.GetGuestPid() <= 0 {
		t.Fatalf("unexpected PingResponse: %+v", pingResp)
	}

	// 2. Verify Exec streams stdout/stderr and preserves zero and non-zero exit codes.
	var stdout, stderr bytes.Buffer
	exitCode, err := client.Exec(ctx, &guestbridge.ExecRequest{
		Argv: []string{"/bin/sh", "-c", "printf 'hello-out'; printf 'hello-err' >&2; exit 7"},
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if exitCode != 7 {
		t.Fatalf("Exec exitCode = %d, want 7", exitCode)
	}
	if stdout.String() != "hello-out" || stderr.String() != "hello-err" {
		t.Fatalf("Exec output mismatch: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	// 3. Verify AttachTerminal opens a live PTY, handles Resize, and streams I/O.
	term, err := client.AttachTerminal(ctx, &guestbridge.TerminalOpen{
		Command: []string{"/bin/sh", "-c", "read line; printf 'ECHO:%s\\n' \"$line\""},
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatalf("AttachTerminal: %v", err)
	}
	if err := term.Resize(100, 30); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if _, err := term.Write([]byte("spacewave-cli\n")); err != nil {
		t.Fatalf("term.Write: %v", err)
	}
	readDone := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(term)
		readDone <- string(data)
	}()
	select {
	case out := <-readDone:
		if !strings.Contains(out, "ECHO:spacewave-cli") {
			t.Fatalf("PTY output = %q, want ECHO:spacewave-cli", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PTY output")
	}
	_ = term.Close()

	// 4. Verify ForwardSpaceRPC allows ONLY the designated throwaway Space and
	// rejects out-of-scope Spaces and disallowed services.
	rpcResp, err := client.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{
		SpaceId:   "space-throwaway-1",
		ServiceId: "s4wave.world.WorldService",
		MethodId:  "GetObject",
		Payload:   []byte("obj-1"),
	})
	if err != nil {
		t.Fatalf("ForwardSpaceRPC(allowed): %v", err)
	}
	if string(rpcResp.GetPayload()) != "s4wave.world.WorldService/GetObject:obj-1" {
		t.Fatalf("unexpected ForwardSpaceRPC payload: %q", string(rpcResp.GetPayload()))
	}
	if forwardedCalls != 1 {
		t.Fatalf("forwardedCalls = %d, want 1", forwardedCalls)
	}

	if _, err := client.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{
		SpaceId:   "space-other-host-secret",
		ServiceId: "s4wave.world.WorldService",
		MethodId:  "GetObject",
		Payload:   []byte("obj-2"),
	}); err == nil || !strings.Contains(err.Error(), guestbridge.ErrSpaceScopeDenied.Error()) {
		t.Fatalf("expected out-of-scope space denial, got: %v", err)
	}
	if _, err := client.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{
		SpaceId:   "space-throwaway-1",
		ServiceId: "s4wave.account.HostKeyService",
		MethodId:  "ExportKey",
	}); err == nil || !strings.Contains(err.Error(), guestbridge.ErrSpaceScopeDenied.Error()) {
		t.Fatalf("expected disallowed service denial, got: %v", err)
	}
	if forwardedCalls != 1 {
		t.Fatalf("out-of-scope RPC unexpectedly reached handler: forwardedCalls=%d", forwardedCalls)
	}
}

// TestSpaceScopeDirect verifies direct SpaceScope error wrapping.
func TestSpaceScopeDirect(t *testing.T) {
	scope := guestbridge.NewSpaceScope("space-a", nil, func(_ context.Context, _, _ string, payload []byte) ([]byte, error) {
		return payload, nil
	})
	if _, err := scope.Forward(t.Context(), &guestbridge.SpaceRPCRequest{
		SpaceId:   "space-b",
		ServiceId: "svc",
		MethodId:  "m",
	}); !errors.Is(err, guestbridge.ErrSpaceScopeDenied) {
		t.Fatalf("expected ErrSpaceScopeDenied, got %v", err)
	}
}

// testUIDispatcher records input events dispatched via GuestUIInspectionService.
type testUIDispatcher struct {
	mtx          sync.Mutex
	keyEvents    map[int32]int
	buttonEvents map[int32]int
	moves        int
}

// MovePointer records a pointer move.
func (d *testUIDispatcher) MovePointer(_ context.Context, _, _ float64) error {
	d.mtx.Lock()
	d.moves++
	d.mtx.Unlock()
	return nil
}

// SetPointerButton updates net pressed count for buttonCode.
func (d *testUIDispatcher) SetPointerButton(_ context.Context, buttonCode int32, pressed bool) error {
	d.mtx.Lock()
	if d.buttonEvents == nil {
		d.buttonEvents = make(map[int32]int)
	}
	if pressed {
		d.buttonEvents[buttonCode]++
	} else {
		d.buttonEvents[buttonCode]--
	}
	d.mtx.Unlock()
	return nil
}

// SetKey updates net pressed count for keyCode.
func (d *testUIDispatcher) SetKey(_ context.Context, keyCode int32, pressed bool) error {
	d.mtx.Lock()
	if d.keyEvents == nil {
		d.keyEvents = make(map[int32]int)
	}
	if pressed {
		d.keyEvents[keyCode]++
	} else {
		d.keyEvents[keyCode]--
	}
	d.mtx.Unlock()
	return nil
}

// TestGuestBridgeUIInspectionPersistentMuxEndToEnd verifies CaptureRegion
// (lossless full + cropped PNG), pruned ReadAccessibilityTree, bidirectional
// TunnelCDP against a real local WebSocket echo server, and InjectInput +
// ReleaseAllInput running concurrently alongside AttachTerminal and Exec over
// ONE persistent muxed GuestBridge connection.
func TestGuestBridgeUIInspectionPersistentMuxEndToEnd(t *testing.T) {
	// Start a real local WebSocket echo server simulating guest Chromium CDP.
	ctx := t.Context()
	cdpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wsConn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer wsConn.CloseNow()
		for {
			msgType, data, err := wsConn.Read(r.Context())
			if err != nil {
				return
			}
			reply := append([]byte("CDP_ECHO:"), data...)
			if err := wsConn.Write(r.Context(), msgType, reply); err != nil {
				return
			}
		}
	}))
	defer cdpServer.Close()
	cdpWSURL := "ws" + strings.TrimPrefix(cdpServer.URL, "http") + "/devtools/browser/test"

	// Build a deterministic 64x48 test image with a distinct 16x12 green region at (10, 8).
	frameImg := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			if x >= 10 && x < 26 && y >= 8 && y < 20 {
				frameImg.SetNRGBA(x, y, color.NRGBA{R: 12, G: 234, B: 56, A: 255})
			} else {
				frameImg.SetNRGBA(x, y, color.NRGBA{R: 40, G: 50, B: 60, A: 255})
			}
		}
	}

	// Start one GuestBridge server with UIBackend attached over a private Unix socket.
	sockDir, err := os.MkdirTemp("/tmp", "sw-gb-ui-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "gb-ui.sock")
	ln, err := (&guestbridge.Address{Kind: guestbridge.TransportUnix, SocketPath: sockPath}).Listen()
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer ln.Close()

	dispatcher := &testUIDispatcher{}
	srv := guest.NewServer([]string{"/bin/sh"}, nil)
	srv.SetUIBackend(&guest.UIBackend{
		Width:  64,
		Height: 48,
		CaptureScreen: func(_ context.Context, _ string) (image.Image, error) {
			return frameImg, nil
		},
		ReadAccessibilityTree: func(_ context.Context, _, _ uint32, _ bool) (*guestbridge.ReadAccessibilityTreeResponse, error) {
			return &guestbridge.ReadAccessibilityTreeResponse{
				Source: "at-spi2",
				Root: &guestbridge.AccessibilityNode{
					Id:   "root",
					Role: "desktop",
					Name: "Spacewave Desktop",
					Children: []*guestbridge.AccessibilityNode{
						{Id: "win-1", Role: "window", Name: "Chromium", Children: []*guestbridge.AccessibilityNode{
							{Id: "btn-1", Role: "button", Name: "Submit"},
							{Id: "txt-1", Role: "textbox", Name: "Search"},
						}},
						{Id: "win-2", Role: "window", Name: "Terminal"},
					},
				},
			}, nil
		},
		InputDispatcher: dispatcher,
	})
	srvCtx, cancelSrv := context.WithCancel(ctx)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.ServeListener(srvCtx, ln)
	}()
	defer func() {
		cancelSrv()
		_ = ln.Close()
		<-srvDone
	}()

	// Dial ONE persistent muxed host.Client and verify "ui-inspect" capability.
	client, err := host.DialUnix(ctx, sockPath)
	if err != nil {
		t.Fatalf("DialUnix: %v", err)
	}
	defer client.Close()
	pingResp, err := client.Ping(ctx, "ui-nonce")
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if !slices.Contains(pingResp.GetCapabilities(), guestbridge.CapabilityUIInspect) {
		t.Fatalf("Ping capabilities %v missing %q", pingResp.GetCapabilities(), guestbridge.CapabilityUIInspect)
	}

	// Open a live AttachTerminal stream concurrently on the SAME persistent mux.
	term, err := client.AttachTerminal(ctx, &guestbridge.TerminalOpen{
		Command: []string{"/bin/sh", "-c", "read line; printf 'MUX_TERM:%s\\n' \"$line\""},
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatalf("AttachTerminal: %v", err)
	}
	defer term.Close()

	// 1. CaptureRegion: full frame + cropped lossless PNG (raw bytes, no base64).
	fullResp, err := client.CaptureRegion(ctx, &guestbridge.CaptureRegionRequest{})
	if err != nil {
		t.Fatalf("CaptureRegion(full): %v", err)
	}
	fullDecoded, err := png.Decode(bytes.NewReader(fullResp.GetPngData()))
	if err != nil || fullDecoded.Bounds().Dx() != 64 || fullDecoded.Bounds().Dy() != 48 {
		t.Fatalf("full PNG decode failed: bounds=%v err=%v", fullDecoded, err)
	}
	cropResp, err := client.CaptureRegion(ctx, &guestbridge.CaptureRegionRequest{
		Region: &guestbridge.Rect{X: 10, Y: 8, Width: 16, Height: 12},
	})
	if err != nil {
		t.Fatalf("CaptureRegion(crop): %v", err)
	}
	cropDecoded, err := png.Decode(bytes.NewReader(cropResp.GetPngData()))
	if err != nil || cropDecoded.Bounds().Dx() != 16 || cropDecoded.Bounds().Dy() != 12 {
		t.Fatalf("crop PNG decode failed: bounds=%v err=%v", cropDecoded, err)
	}
	c := color.NRGBAModel.Convert(cropDecoded.At(0, 0)).(color.NRGBA)
	if c.R != 12 || c.G != 234 || c.B != 56 || c.A != 255 {
		t.Fatalf("cropped pixel mismatch: got %+v, want {12 234 56 255}", c)
	}

	// 2. ReadAccessibilityTree: verify configurable max_nodes pruning.
	treeResp, err := client.ReadAccessibilityTree(ctx, &guestbridge.ReadAccessibilityTreeRequest{MaxNodes: 3})
	if err != nil {
		t.Fatalf("ReadAccessibilityTree: %v", err)
	}
	if treeResp.GetNodeCount() != 3 || !treeResp.GetTruncated() || treeResp.GetSource() != "at-spi2" {
		t.Fatalf("unexpected pruned tree response: count=%d truncated=%v source=%q",
			treeResp.GetNodeCount(), treeResp.GetTruncated(), treeResp.GetSource())
	}

	// 3. TunnelCDP: bidirectional JSON exchange over the same muxed connection.
	tunnel, err := client.TunnelCDP(ctx, cdpWSURL)
	if err != nil {
		t.Fatalf("TunnelCDP: %v", err)
	}
	cdpPayload := []byte(`{"id":1,"method":"Runtime.evaluate","params":{"expression":"1+1"}}`)
	if err := tunnel.Send(cdpPayload, false); err != nil {
		t.Fatalf("tunnel.Send: %v", err)
	}
	reply, isBin, err := tunnel.Recv()
	if err != nil {
		t.Fatalf("tunnel.Recv: %v", err)
	}
	if isBin || string(reply) != "CDP_ECHO:"+string(cdpPayload) {
		t.Fatalf("unexpected CDP reply: isBin=%v data=%q", isBin, string(reply))
	}
	_ = tunnel.Close()

	// 4. InjectInput + ReleaseAllInput with concurrent Exec on the SAME mux.
	startInput := time.Now()
	if _, err := client.InjectInput(ctx, &guestbridge.InjectInputRequest{
		SessionId: "viewer-1",
		Kind:      guestbridge.UIInputKind_UI_INPUT_KIND_KEY,
		KeyCode:   "ShiftLeft",
		Pressed:   true,
	}); err != nil {
		t.Fatalf("InjectInput(ShiftLeft): %v", err)
	}
	btnResp, err := client.InjectInput(ctx, &guestbridge.InjectInputRequest{
		SessionId: "viewer-1",
		Kind:      guestbridge.UIInputKind_UI_INPUT_KIND_POINTER_BUTTON,
		X:         0.5,
		Y:         0.5,
		Button:    0x110,
		Pressed:   true,
	})
	if err != nil {
		t.Fatalf("InjectInput(BTN_LEFT): %v", err)
	}
	inputRTT := time.Since(startInput)
	t.Logf("measured GuestBridge InjectInput round-trip (2 events): %s", inputRTT)
	if !btnResp.GetAccepted() || btnResp.GetHeldKeys() != 1 || btnResp.GetHeldButtons() != 1 {
		t.Fatalf("unexpected held counts: %+v", btnResp)
	}

	var execOut bytes.Buffer
	code, err := client.Exec(ctx, &guestbridge.ExecRequest{Argv: []string{"/bin/sh", "-c", "printf 'MUX_EXEC_OK'"}}, &execOut, nil)
	if err != nil || code != 0 || execOut.String() != "MUX_EXEC_OK" {
		t.Fatalf("concurrent Exec failed: code=%d out=%q err=%v", code, execOut.String(), err)
	}

	relResp, err := client.ReleaseAllInput(ctx, "viewer-1")
	if err != nil {
		t.Fatalf("ReleaseAllInput: %v", err)
	}
	if relResp.GetReleasedKeys() != 1 || relResp.GetReleasedButtons() != 1 {
		t.Fatalf("ReleaseAllInput = %+v, want 1 key and 1 button released", relResp)
	}
	dispatcher.mtx.Lock()
	for k, n := range dispatcher.keyEvents {
		if n != 0 {
			t.Fatalf("stuck key code %d count=%d", k, n)
		}
	}
	for b, n := range dispatcher.buttonEvents {
		if n != 0 {
			t.Fatalf("stuck button code 0x%x count=%d", b, n)
		}
	}
	dispatcher.mtx.Unlock()

	// Confirm the concurrent AttachTerminal stream still completes cleanly on the same mux.
	if _, err := term.Write([]byte("hello-mux\n")); err != nil {
		t.Fatalf("term.Write: %v", err)
	}
	termOut, _ := io.ReadAll(term)
	if !strings.Contains(string(termOut), "MUX_TERM:hello-mux") {
		t.Fatalf("concurrent AttachTerminal output = %q", string(termOut))
	}
}
