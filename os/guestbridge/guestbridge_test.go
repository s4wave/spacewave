package guestbridge_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
