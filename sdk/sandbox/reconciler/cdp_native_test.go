//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// cdpCrossDeviceFixture wires a hosting Device running a sandbox reconciler and
// synthetic GuestBridge browser, plus a separate remote viewer Device and an
// unauthorized outsider Device over loopback UDP SessionTransports.
type cdpCrossDeviceFixture struct {
	// browser is the guest loopback WebSocket CDP echo server.
	browser *fakeBrowser
	// browserPort is the numeric loopback port of browser.
	browserPort uint32
	// tb holds the shared Space World engine and state.
	tb *world_testbed.Testbed
	// rt is the fake sandbox runtime tracking live attachments and exit.
	rt *guestRuntime
	// reconciler drives the sandbox on the hosting Device.
	reconciler *Reconciler
	// hostSession is the hosting Device Session transport.
	hostSession *transport.SessionTransport
	// viewerBus is the authorized remote Device bus.
	viewerBus *testbed.Testbed
	// viewerSession is the authorized remote Device Session transport.
	viewerSession *transport.SessionTransport
	// outsiderSession is an unauthorized Device Session transport.
	outsiderSession *transport.SessionTransport
	// revoked switches write authorization off for the viewer peer.
	revoked atomic.Bool
	// resourceRPC is a StarPC client targeting the viewer SandboxResource mux.
	resourceRPC srpc.Client
	// serviceClient is the typed SandboxResourceService client for the viewer.
	serviceClient s4wave_sandbox.SRPCSandboxResourceServiceClient
}

// newCDPCrossDeviceFixture boots one running sandbox on a hosting Device and
// returns clients from an authorized remote Device and an unauthorized outsider.
func newCDPCrossDeviceFixture(ctx context.Context, t *testing.T) *cdpCrossDeviceFixture {
	t.Helper()
	f := &cdpCrossDeviceFixture{
		browser: startFakeBrowser(t),
	}
	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(strings.Split(f.browser.url, "/devtools")[0], "ws://"))
	if err != nil {
		t.Fatalf("parse fake browser port: %v", err)
	}
	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		t.Fatalf("parse fake browser port uint: %v", err)
	}
	f.browserPort = uint32(portNum)

	// Start the guest GuestBridge server and wire the hosting runtime client.
	srv := guest.NewServer([]string{"/bin/sh"}, nil)
	srv.SetUIBackend(&guest.UIBackend{Width: 64, Height: 48})
	t.Cleanup(func() { _ = srv.Close(context.WithoutCancel(ctx)) })
	hostConn, guestConn := net.Pipe()
	go func() { _ = srv.ServeRWC(ctx, guestConn) }()
	bridge, err := guestbridge_host.NewClient(ctx, hostConn)
	if err != nil {
		t.Fatalf("guestbridge NewClient: %v", err)
	}
	t.Cleanup(func() { _ = bridge.Close() })

	// Start hosting, viewer, and outsider Devices on separate SessionTransports.
	var viewerID peer.ID
	refuse := errors.New("not a space writer")
	hostBus, hostSession, hostAddr := startTestDevice(ctx, t, nil,
		transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return refuse }),
		transport.WithLinkAuthorizer(func(context.Context, peer.ID) error { return nil }),
		transport.WithSpaceWriterAuthorizer(func(_ context.Context, spaceID string, remote peer.ID) error {
			if spaceID != guestTestSpace || remote != viewerID || f.revoked.Load() {
				return refuse
			}
			return nil
		}),
	)
	f.hostSession = hostSession
	peers := map[peer.ID]string{hostSession.GetPeerID(): hostAddr}
	admitAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	viewerBus, viewerSession, _ := startTestDevice(ctx, t, peers, admitAll)
	viewerID = viewerSession.GetPeerID()
	f.viewerBus = viewerBus
	f.viewerSession = viewerSession
	_, outsiderSession, _ := startTestDevice(ctx, t, peers, admitAll)
	f.outsiderSession = outsiderSession

	// Seed the World with the hosting Device and a booting sandbox.
	tb := world_testbed.MustDefault(t, ctx)
	f.tb = tb
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		obj, err := tx.CreateObject(ctx, guestTestDevice, nil)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_device.Device{Label: "host", PeerId: hostSession.GetPeerID().String()}, true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatalf("seed host device: %v", err)
	}
	f.apply(ctx, t, s4wave_sandbox.NewCreateSandboxOp(guestTestSandbox, "Browser", &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Backend:        &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{Accel: "kvm"}},
	}, "", time.Now()))

	// Start the sandbox reconciler on the hosting Device.
	f.rt = &guestRuntime{
		exit:   make(chan int, 1),
		client: bridge.RPCClient(),
	}
	registry, err := forge_sandbox.NewRegistry(ctx, f.rt)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	f.reconciler = New(logrus.NewEntry(logrus.New()), hostBus.Bus, tb.Engine, tb.WorldState,
		hostSession.GetPeerID(), "forge/worker/1", guestTestDevice, registry, nil)
	f.reconciler.SetSpaceID(guestTestSpace)
	t.Cleanup(func() { f.reconciler.Close(context.WithoutCancel(ctx)) })
	f.setState(ctx, t, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING)

	// Build the remote viewer SandboxResource clients.
	resource := s4wave_sandbox.NewSandboxResource(viewerBus.Bus, tb.WorldState, viewerID, guestTestSpace, guestTestSandbox)
	f.resourceRPC = srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(resource.GetMux())))
	f.serviceClient = s4wave_sandbox.NewSRPCSandboxResourceServiceClient(f.resourceRPC)
	return f
}

// apply commits one World op in tests.
func (f *cdpCrossDeviceFixture) apply(ctx context.Context, t *testing.T, op world.Operation) {
	t.Helper()
	if _, _, err := f.tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
		t.Fatalf("ApplyWorldOp(%s): %v", op.TypeID(), err)
	}
}

// setState transitions the sandbox desired state and runs one reconcile pass.
func (f *cdpCrossDeviceFixture) setState(ctx context.Context, t *testing.T, state s4wave_sandbox.SandboxLifecycleState) {
	t.Helper()
	f.apply(ctx, t, s4wave_sandbox.NewSetSandboxStateOp(guestTestSandbox, state, "", false, time.Now()))
	if _, err := f.reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(%s): %v", state, err)
	}
}

// directGuestClient opens a direct Bifrost StarPC client to GuestProtocolID on
// the hosting Device from session, bypassing SandboxResource.
func (f *cdpCrossDeviceFixture) directGuestClient(session *transport.SessionTransport) guestbridge.SRPCGuestUIInspectionServiceClient {
	rpc := srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		session.GetChildBus(),
		s4wave_sandbox.GuestProtocolID(guestTestSpace, guestTestSandbox),
		session.GetPeerID(),
		f.hostSession.GetPeerID(),
		0,
	))
	return guestbridge.NewSRPCGuestUIInspectionServiceClient(rpc)
}

// TestSandboxResourceServiceTunnelCDPCrossDevice proves that a remote Device
// can dial TunnelCDP via SandboxResourceService (DialCDP, DialCDPPort) and via
// NewGuestClient, exchanging bidirectional JSON and 2 MiB screenshot frames.
func TestSandboxResourceServiceTunnelCDPCrossDevice(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	f := newCDPCrossDeviceFixture(ctx, t)

	// 1. Dial through SandboxResourceService via DialCDPPort.
	tunnel, err := s4wave_sandbox.DialCDPPort(ctx, f.serviceClient, f.browserPort, "/devtools/browser/1")
	if err != nil {
		t.Fatalf("DialCDPPort: %v", err)
	}
	upgrade := <-f.browser.connected
	for _, header := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if got := upgrade.Header.Get(header); got != "" {
			t.Fatalf("guest browser upgrade received forbidden %s header", header)
		}
	}
	cmd := []byte(`{"id":1,"method":"Page.navigate","params":{"url":"https://example.invalid"}}`)
	if err := tunnel.Send(cmd, false); err != nil {
		t.Fatalf("tunnel.Send(cmd): %v", err)
	}
	if reply, isBin, err := tunnel.Recv(); err != nil || isBin || !bytes.Equal(reply, cmd) {
		t.Fatalf("tunnel.Recv(cmd) = (%q, %v, %v), want %q", reply, isBin, err, cmd)
	}
	if err := tunnel.Send([]byte("screenshot"), false); err != nil {
		t.Fatalf("tunnel.Send(screenshot): %v", err)
	}
	if reply, _, err := tunnel.Recv(); err != nil || len(reply) != 2<<20 {
		t.Fatalf("screenshot reply len=%d err=%v, want %d", len(reply), err, 2<<20)
	}
	if err := tunnel.Close(); err != nil {
		t.Fatalf("tunnel.Close: %v", err)
	}
	<-f.browser.closed
	waitGuestTest(ctx, t, "closed SandboxResourceService tunnel attachment", func() bool { return f.rt.open.Load() == 0 })

	// 2. Dial through NewGuestClient (GLaDOS webcdp-compatible surface).
	guestClient := s4wave_sandbox.NewGuestClient(f.resourceRPC)
	gbTunnel, err := guestClient.TunnelCDPPort(ctx, f.browserPort, "/devtools/browser/2")
	if err != nil {
		t.Fatalf("NewGuestClient.TunnelCDPPort: %v", err)
	}
	<-f.browser.connected
	ping := []byte(`{"id":2,"method":"Runtime.evaluate"}`)
	if err := gbTunnel.Send(ping, false); err != nil {
		t.Fatalf("gbTunnel.Send: %v", err)
	}
	if reply, isBin, err := gbTunnel.Recv(); err != nil || isBin || !bytes.Equal(reply, ping) {
		t.Fatalf("gbTunnel.Recv = (%q, %v, %v), want %q", reply, isBin, err, ping)
	}
	if err := gbTunnel.Close(); err != nil {
		t.Fatalf("gbTunnel.Close: %v", err)
	}
	<-f.browser.closed
	waitGuestTest(ctx, t, "closed NewGuestClient tunnel attachment", func() bool { return f.rt.open.Load() == 0 })
}

// TestSandboxTunnelCDPAuthorizationAndBounds verifies unauthorized peer refusal,
// invalid port rejection, and oversized chunk rejection across both
// SandboxResourceService and direct GuestProtocolID streams.
func TestSandboxTunnelCDPAuthorizationAndBounds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	f := newCDPCrossDeviceFixture(ctx, t)

	// Confirm outsider peer is refused before opening any guest attachment.
	openedBefore := f.rt.opened.Load()
	outsider := guestbridge_host.NewClientWithRPC(srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		f.outsiderSession.GetChildBus(),
		s4wave_sandbox.GuestProtocolID(guestTestSpace, guestTestSandbox),
		f.outsiderSession.GetPeerID(),
		f.hostSession.GetPeerID(),
		0,
	)))
	if _, err := outsider.TunnelCDP(ctx, f.browser.url); err == nil {
		t.Fatal("unauthorized outsider opened TunnelCDP, want refusal")
	}
	if got := f.rt.opened.Load(); got != openedBefore {
		t.Fatalf("unauthorized peer opened %d guest attachments, want 0", got-openedBefore)
	}

	// Reject invalid ports and non-loopback targets via SandboxResourceService
	// and via raw direct stream bypass without opening any guest attachment.
	if _, err := s4wave_sandbox.DialCDPPort(ctx, f.serviceClient, 70000, "/devtools/browser"); err == nil {
		t.Fatal("DialCDPPort(70000) succeeded, want port range error")
	}
	for _, badURL := range []string{
		"ws://127.0.0.1:0/devtools/browser",
		"ws://127.0.0.1:65536/devtools/browser",
		"ws://10.0.0.1:9222/devtools/browser",
	} {
		rawSvc, err := f.serviceClient.TunnelCDP(ctx)
		if err != nil {
			t.Fatalf("raw SandboxResourceService.TunnelCDP: %v", err)
		}
		_ = rawSvc.Send(&guestbridge.CDPFrame{
			Kind:      guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN,
			TargetUrl: badURL,
		})
		frame, recvErr := rawSvc.Recv()
		if recvErr == nil && frame.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR {
			t.Fatalf("SandboxResourceService bad URL %q got (%v, %v), want error", badURL, frame.GetKind(), recvErr)
		}
		_ = rawSvc.Close()

		rawDirect, err := f.directGuestClient(f.viewerSession).TunnelCDP(ctx)
		if err != nil {
			t.Fatalf("raw direct TunnelCDP: %v", err)
		}
		_ = rawDirect.Send(&guestbridge.CDPFrame{
			Kind:      guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN,
			TargetUrl: badURL,
		})
		frame, recvErr = rawDirect.Recv()
		if recvErr == nil && frame.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR {
			t.Fatalf("direct host bad URL %q got (%v, %v), want error", badURL, frame.GetKind(), recvErr)
		}
		_ = rawDirect.Close()
	}
	if got := f.rt.opened.Load(); got != openedBefore {
		t.Fatalf("invalid target URLs opened %d guest attachments, want 0", got-openedBefore)
	}

	// Reject oversized chunk payloads (> MaxCDPChunkBytes) at client and host relay.
	oversized := make([]byte, guestbridge.MaxCDPChunkBytes+1)
	tunnel, err := s4wave_sandbox.DialCDP(ctx, f.serviceClient, f.browser.url)
	if err != nil {
		t.Fatalf("DialCDP: %v", err)
	}
	<-f.browser.connected
	if err := tunnel.Send(oversized, false); err == nil {
		t.Fatal("tunnel.Send(oversized) = nil, want error")
	}
	_ = tunnel.Close()
	<-f.browser.closed
	waitGuestTest(ctx, t, "oversize test tunnel close", func() bool { return f.rt.open.Load() == 0 })

	rawDirect, err := f.directGuestClient(f.viewerSession).TunnelCDP(ctx)
	if err != nil {
		t.Fatalf("raw direct TunnelCDP(oversize): %v", err)
	}
	defer rawDirect.Close()
	if err := rawDirect.Send(&guestbridge.CDPFrame{
		Kind:      guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN,
		TargetUrl: f.browser.url,
	}); err != nil {
		t.Fatalf("send direct OPEN: %v", err)
	}
	ready, err := rawDirect.Recv()
	if err != nil || ready.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_READY {
		t.Fatalf("direct READY = (%v, %v)", ready.GetKind(), err)
	}
	<-f.browser.connected
	if err := rawDirect.Send(&guestbridge.CDPFrame{
		Kind:    guestbridge.CDPFrameKind_CDP_FRAME_KIND_DATA,
		Payload: oversized,
	}); err == nil {
		frame, recvErr := rawDirect.Recv()
		if recvErr == nil && frame.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR {
			t.Fatalf("direct oversized DATA got (%v, %v), want ERROR or error", frame.GetKind(), recvErr)
		}
	}
	<-f.browser.closed
	waitGuestTest(ctx, t, "direct oversized tunnel teardown", func() bool { return f.rt.open.Load() == 0 })
}

// TestSandboxTunnelCDPLivenessAndTeardown verifies synchronous drain of active
// CDP tunnels on sandbox stop, guest exit, and reconciler Close, and proves
// missing/stopped/exited sandboxes refuse TunnelCDP without retrying dead CIDs.
func TestSandboxTunnelCDPLivenessAndTeardown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	f := newCDPCrossDeviceFixture(ctx, t)

	// 1. Missing sandbox object key refuses TunnelCDP immediately.
	missingRes := s4wave_sandbox.NewSandboxResource(
		f.viewerBus.Bus, f.tb.WorldState, f.viewerSession.GetPeerID(), guestTestSpace, "sandbox/does-not-exist",
	)
	missingClient := s4wave_sandbox.NewSRPCSandboxResourceServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(missingRes.GetMux()))),
	)
	if _, err := s4wave_sandbox.DialCDP(ctx, missingClient, f.browser.url); err == nil {
		t.Fatal("DialCDP to missing sandbox succeeded, want error")
	}

	// 2. Stopping the sandbox synchronously drains active CDP streams before
	// ReconcilePass returns, and subsequent dials refuse without touching rt.Attach.
	tunnel1, err := s4wave_sandbox.DialCDP(ctx, f.serviceClient, f.browser.url)
	if err != nil {
		t.Fatalf("DialCDP(1): %v", err)
	}
	<-f.browser.connected
	tunnel2, err := s4wave_sandbox.DialCDP(ctx, f.serviceClient, f.browser.url)
	if err != nil {
		t.Fatalf("DialCDP(2): %v", err)
	}
	<-f.browser.connected
	f.setState(ctx, t, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT)
	if open := f.rt.open.Load(); open != 0 {
		t.Fatalf("open guest attachments right after DORMANT stop = %d, want 0 (synchronous drain)", open)
	}
	<-f.browser.closed
	<-f.browser.closed
	if _, _, err := tunnel1.Recv(); err == nil {
		t.Fatal("tunnel1 survived sandbox stop")
	}
	if _, _, err := tunnel2.Recv(); err == nil {
		t.Fatal("tunnel2 survived sandbox stop")
	}
	openedAfterStop := f.rt.opened.Load()
	if _, err := s4wave_sandbox.DialCDP(ctx, f.serviceClient, f.browser.url); err == nil {
		t.Fatal("DialCDP to stopped sandbox succeeded, want refusal")
	}
	if got := f.rt.opened.Load(); got != openedAfterStop {
		t.Fatalf("stopped sandbox dial triggered %d Attach calls, want 0", got-openedAfterStop)
	}

	// 3. Reboot and simulate an abnormal guest exit: active tunnel terminates,
	// attachment drains, and direct attacher refuses with ErrRuntimeNotFound.
	f.setState(ctx, t, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING)
	tunnelExit, err := s4wave_sandbox.DialCDP(ctx, f.serviceClient, f.browser.url)
	if err != nil {
		t.Fatalf("DialCDP(after reboot): %v", err)
	}
	<-f.browser.connected
	f.rt.exit <- 1
	<-f.browser.closed
	if _, _, err := tunnelExit.Recv(); err == nil {
		t.Fatal("tunnel survived abnormal guest exit")
	}
	waitGuestTest(ctx, t, "exited sandbox cleanup", func() bool {
		sb, lookupErr := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, f.tb.WorldState, guestTestSandbox)
		return lookupErr == nil && sb.GetObservedState() == s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED && f.rt.open.Load() == 0
	})
	openedAfterExit := f.rt.opened.Load()
	if _, err := s4wave_sandbox.DialCDP(ctx, f.serviceClient, f.browser.url); err == nil {
		t.Fatal("DialCDP to exited sandbox succeeded, want refusal")
	}
	if got := f.rt.opened.Load(); got != openedAfterExit {
		t.Fatalf("exited sandbox dial triggered %d Attach calls, want 0", got-openedAfterExit)
	}
	// Confirm direct guestAttacher returns ErrRuntimeNotFound with zero Attach calls.
	deadAttacher := f.reconciler.newGuestAttacher(guestTestSandbox, f.rt, "dead-runtime-id")
	if _, err := deadAttacher.attach(ctx, &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_GUEST_BRIDGE,
		Name: guestTestSandbox,
	}); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
		t.Fatalf("dead guestAttacher.attach err = %v, want ErrRuntimeNotFound", err)
	}
	if got := f.rt.opened.Load(); got != openedAfterExit {
		t.Fatalf("dead guestAttacher triggered %d Attach calls, want 0", got-openedAfterExit)
	}

	// 4. Reboot and close the hosting Reconciler while a CDP tunnel is active:
	// Close must synchronously cancel and drain all active streams and attachments.
	f.setState(ctx, t, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING)
	tunnelClose, err := s4wave_sandbox.DialCDP(ctx, f.serviceClient, f.browser.url)
	if err != nil {
		t.Fatalf("DialCDP(before reconciler Close): %v", err)
	}
	<-f.browser.connected
	f.reconciler.Close(ctx)
	if open := f.rt.open.Load(); open != 0 {
		t.Fatalf("open guest attachments right after reconciler.Close = %d, want 0", open)
	}
	<-f.browser.closed
	if _, _, err := tunnelClose.Recv(); err == nil {
		t.Fatal("tunnel survived reconciler.Close")
	}
}

// TestSandboxTunnelCDPRouteInvalidationNoDeadlock proves that stopping the
// viewer Session transport while an open TunnelCDP stream is idle cancels the
// relay promptly without deadlocking on caller.MsgRecv and drains the guest.
func TestSandboxTunnelCDPRouteInvalidationNoDeadlock(t *testing.T) {
	// Set up a running sandbox on a hosting Device and a viewer Device with its
	// own cancelable SessionTransport lifecycle.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	browser := startFakeBrowser(t)
	srv := guest.NewServer([]string{"/bin/sh"}, nil)
	srv.SetUIBackend(&guest.UIBackend{Width: 64, Height: 48})
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()
	hostConn, guestConn := net.Pipe()
	go func() { _ = srv.ServeRWC(ctx, guestConn) }()
	bridge, err := guestbridge_host.NewClient(ctx, hostConn)
	if err != nil {
		t.Fatalf("guestbridge NewClient: %v", err)
	}
	defer bridge.Close()

	var viewerID peer.ID
	refuse := errors.New("not a space writer")
	hostBus, hostSession, hostAddr := startTestDevice(ctx, t, nil,
		transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return refuse }),
		transport.WithLinkAuthorizer(func(context.Context, peer.ID) error { return nil }),
		transport.WithSpaceWriterAuthorizer(func(_ context.Context, spaceID string, remote peer.ID) error {
			if spaceID != guestTestSpace || remote != viewerID {
				return refuse
			}
			return nil
		}),
	)
	viewerTransportCtx, stopViewerTransport := context.WithCancel(ctx)
	defer stopViewerTransport()
	peers := map[peer.ID]string{hostSession.GetPeerID(): hostAddr}
	admitAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	viewerBus, viewerSession, _ := startTestDevice(viewerTransportCtx, t, peers, admitAll)
	viewerID = viewerSession.GetPeerID()

	// Seed the World and boot the sandbox on the hosting Device.
	tb := world_testbed.MustDefault(t, ctx)
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		obj, err := tx.CreateObject(ctx, guestTestDevice, nil)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_device.Device{Label: "host", PeerId: hostSession.GetPeerID().String()}, true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatalf("seed host device: %v", err)
	}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewCreateSandboxOp(guestTestSandbox, "Browser", &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Backend:        &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{Accel: "kvm"}},
	}, "", time.Now()), ""); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	rt := &guestRuntime{client: bridge.RPCClient()}
	registry, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	reconciler := New(logrus.NewEntry(logrus.New()), hostBus.Bus, tb.Engine, tb.WorldState,
		hostSession.GetPeerID(), "forge/worker/1", guestTestDevice, registry, nil)
	reconciler.SetSpaceID(guestTestSpace)
	defer reconciler.Close(context.WithoutCancel(ctx))
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(
		guestTestSandbox, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, time.Now(),
	), ""); err != nil {
		t.Fatalf("set booting: %v", err)
	}
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass: %v", err)
	}

	// Open an idle TunnelCDP stream through SandboxResourceService, verify one
	// echo round-trip, then invalidate the viewer transport while the stream sits idle.
	resource := s4wave_sandbox.NewSandboxResource(viewerBus.Bus, tb.WorldState, viewerID, guestTestSpace, guestTestSandbox)
	svcClient := s4wave_sandbox.NewSRPCSandboxResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(resource.GetMux()))))
	tunnel, err := s4wave_sandbox.DialCDP(ctx, svcClient, browser.url)
	if err != nil {
		t.Fatalf("DialCDP: %v", err)
	}
	<-browser.connected
	if err := tunnel.Send([]byte(`{"id":1,"method":"Browser.getVersion"}`), false); err != nil {
		t.Fatalf("tunnel.Send: %v", err)
	}
	if _, _, err := tunnel.Recv(); err != nil {
		t.Fatalf("tunnel.Recv: %v", err)
	}

	// Stop the viewer Session transport while neither side sends or cancels tunnel ctx.
	recvDone := make(chan error, 1)
	go func() {
		_, _, recvErr := tunnel.Recv()
		recvDone <- recvErr
	}()
	stopViewerTransport()
	select {
	case recvErr := <-recvDone:
		if recvErr == nil {
			t.Fatal("idle tunnel.Recv succeeded after viewer route invalidation, want error")
		}
	case <-ctx.Done():
		t.Fatal("deadlocked waiting for idle TunnelCDP stream after viewer route invalidation")
	}
	<-browser.closed
	waitGuestTest(ctx, t, "guest attachment after viewer route invalidation", func() bool { return rt.open.Load() == 0 })
}
