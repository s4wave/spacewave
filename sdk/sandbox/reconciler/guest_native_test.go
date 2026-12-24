//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"bytes"
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	websocket "github.com/aperturerobotics/go-websocket"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/crypto"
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

const (
	// guestTestSpace is the Space that holds the sandbox.
	guestTestSpace = "01jgueststestspace00000000"
	// guestTestSandbox is the sandbox's object key.
	guestTestSandbox = "sandbox/browser"
	// guestTestDevice is the hosting Device's object key.
	guestTestDevice = "device/host"
)

// guestRuntime is a fake backend whose sandboxes share one live guest.
type guestRuntime struct {
	fakeSandboxRuntime
	// client reaches the guest as the backend's private bridge would.
	client srpc.Client
	// opened counts guest attachments ever opened.
	opened atomic.Int32
	// open counts guest attachments not yet closed.
	open atomic.Int32
}

// Attach returns the guest's client and tracks its release.
func (r *guestRuntime) Attach(ctx context.Context, id string, attachment *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	if attachment.GetKind() != forge_sandbox.AttachmentKind_ATTACHMENT_KIND_GUEST_BRIDGE {
		return r.fakeSandboxRuntime.Attach(ctx, id, attachment)
	}
	r.opened.Add(1)
	r.open.Add(1)
	return &forge_sandbox.AttachSession{
		Kind:            attachment.GetKind(),
		GuestClient:     r.client,
		CloseAttachment: func() error { r.open.Add(-1); return nil },
	}, nil
}

// countingMounter counts the mounts a guest was asked to make.
type countingMounter struct {
	// calls counts requests.
	calls atomic.Int32
}

// MountUnixFS refuses and counts the request.
func (m *countingMounter) MountUnixFS(context.Context, string, *unixfs.FSHandle, bool) (guest.Mounted, error) {
	m.calls.Add(1)
	return nil, errors.New("refused")
}

// MountTmpfs refuses and counts the request.
func (m *countingMounter) MountTmpfs(string, bool) error {
	m.calls.Add(1)
	return errors.New("refused")
}

// fakeBrowser is the guest's browser: a DevTools endpoint on guest loopback.
type fakeBrowser struct {
	// url is the DevTools address inside the guest.
	url string
	// connected receives the request that opened each DevTools connection.
	connected chan *http.Request
	// closed receives once per DevTools connection that ended.
	closed chan struct{}
}

// startFakeBrowser serves DevTools connections that echo each command, and
// answer "screenshot" with a reply of 2 MiB.
func startFakeBrowser(t *testing.T) *fakeBrowser {
	t.Helper()
	b := &fakeBrowser{connected: make(chan *http.Request, 8), closed: make(chan struct{}, 8)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			_ = conn.CloseNow()
			b.closed <- struct{}{}
		}()
		b.connected <- r.Clone(context.Background())
		for {
			kind, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if string(data) == "screenshot" {
				data = bytes.Repeat([]byte("P"), 2<<20)
			}
			if err := conn.Write(r.Context(), kind, data); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	b.url = "ws" + strings.TrimPrefix(srv.URL, "http") + "/devtools/browser/1"
	return b
}

// startTestDevice runs one Device's Session transport on a bus of its own, as a
// separate daemon has. The transport listens on loopback UDP.
func startTestDevice(ctx context.Context, t *testing.T, peers map[peer.ID]string, opts ...transport.SessionTransportOption) (*testbed.Testbed, *transport.SessionTransport, string) {
	// Start the daemon's bus and its Session transport.
	t.Helper()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	st, err := transport.NewSessionTransport(logrus.NewEntry(logrus.New()), tb.Bus, key, "", "", opts...)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = st.Execute(ctx) }()
	if err := st.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	// Listen, and dial the given peers on demand.
	addr, err := st.StartUDP(ctx, transport.UDPConfig{ListenAddr: "127.0.0.1:0", Peers: peers})
	if err != nil {
		t.Fatal(err)
	}
	return tb, st, addr.String()
}

// waitGuestTest fails unless cond holds soon.
func waitGuestTest(ctx context.Context, t *testing.T, what string, cond func() bool) {
	t.Helper()
	for !cond() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// TestGuestCrossDevice drives the browser of a sandbox from another Device over
// the Sessions' authenticated link, and checks who may, what they may call, and
// that every end of a call cleans up the other end.
func TestGuestCrossDevice(t *testing.T) {
	// Run a guest with a browser and a mounter.
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	browser, mounter := startFakeBrowser(t), &countingMounter{}
	srv := guest.NewServer([]string{"/bin/sh"}, guestbridge.NewSpaceScope(guestTestSpace, nil,
		func(context.Context, string, string, []byte) ([]byte, error) { return []byte("space data"), nil }))
	srv.SetUIBackend(&guest.UIBackend{Width: 64, Height: 48})
	srv.SetMounter(mounter)
	defer func() { _ = srv.Close(context.WithoutCancel(ctx)) }()

	// Connect the hosting Device's runtime to it.
	hostConn, guestConn := net.Pipe()
	go func() { _ = srv.ServeRWC(ctx, guestConn) }()
	bridge, err := guestbridge_host.NewClient(ctx, hostConn)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	// Run the hosting Device. Its links accept any peer, no peer has account
	// access, and only the viewer may write to the Space.
	var viewerID peer.ID
	var revoked atomic.Bool
	refuse := errors.New("not a member")
	hostBus, hostSession, hostAddr := startTestDevice(ctx, t, nil,
		transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return refuse }),
		transport.WithLinkAuthorizer(func(context.Context, peer.ID) error { return nil }),
		transport.WithSpaceWriterAuthorizer(func(_ context.Context, spaceID string, remote peer.ID) error {
			if spaceID != guestTestSpace || remote != viewerID || revoked.Load() {
				return refuse
			}
			return nil
		}),
	)

	// Run the viewer's Device and one of a peer outside the Space.
	dial := map[peer.ID]string{hostSession.GetPeerID(): hostAddr}
	admitAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	viewerBus, viewerSession, _ := startTestDevice(ctx, t, dial, admitAll)
	_, outsiderSession, _ := startTestDevice(ctx, t, dial, admitAll)
	viewerID = viewerSession.GetPeerID()

	// Create the Device and the sandbox in the Space both Devices see.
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
		t.Fatal(err)
	}
	apply := func(op world.Operation) {
		t.Helper()
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
			t.Fatalf("ApplyWorldOp(%s): %v", op.TypeID(), err)
		}
	}
	apply(s4wave_sandbox.NewCreateSandboxOp(guestTestSandbox, "Browser", &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Backend:        &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{Accel: "kvm"}},
	}, "", time.Now()))

	// Start the sandbox on the hosting Device.
	rt := &guestRuntime{client: bridge.RPCClient()}
	registry, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	reconciler := New(logrus.NewEntry(logrus.New()), hostBus.Bus, tb.Engine, tb.WorldState,
		hostSession.GetPeerID(), "forge/worker/1", guestTestDevice, registry, nil)
	reconciler.SetSpaceID(guestTestSpace)
	defer reconciler.Close(context.WithoutCancel(ctx))
	setState := func(state s4wave_sandbox.SandboxLifecycleState) {
		t.Helper()
		apply(s4wave_sandbox.NewSetSandboxStateOp(guestTestSandbox, state, "", false, time.Now()))
		if _, err := reconciler.ReconcilePass(ctx); err != nil {
			t.Fatalf("ReconcilePass(%s): %v", state, err)
		}
	}
	setState(s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING)

	// Call the guest through the viewer's own sandbox resource.
	resource := s4wave_sandbox.NewSandboxResource(viewerBus.Bus, tb.WorldState, viewerID, guestTestSpace, guestTestSandbox)
	viewer := guestbridge_host.NewClientWithRPC(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(resource.GetMux()))))
	openTunnel := func(ctx context.Context) *guestbridge_host.CDPTunnel {
		t.Helper()
		tunnel, err := viewer.TunnelCDP(ctx, browser.url)
		if err != nil {
			t.Fatalf("TunnelCDP: %v", err)
		}
		return tunnel
	}
	idle := func() bool { return rt.open.Load() == 0 }

	// Drive the browser, including a reply the size of a screenshot.
	tunnel := openTunnel(ctx)
	upgrade := <-browser.connected
	for _, header := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if got := upgrade.Header.Get(header); got != "" {
			t.Fatalf("the browser received a %s header", header)
		}
	}
	command := `{"id":1,"method":"Page.navigate"}`
	if err := tunnel.Send([]byte(command), false); err != nil {
		t.Fatal(err)
	}
	if reply, binary, err := tunnel.Recv(); err != nil || binary || string(reply) != command {
		t.Fatalf("reply = %q binary=%v, %v", reply, binary, err)
	}
	if err := tunnel.Send([]byte("screenshot"), false); err != nil {
		t.Fatal(err)
	}
	if reply, _, err := tunnel.Recv(); err != nil || len(reply) != 2<<20 {
		t.Fatalf("screenshot reply has %d bytes, %v, want %d", len(reply), err, 2<<20)
	}

	// Other guest calls share the link while the tunnel is open.
	var stdout bytes.Buffer
	if code, err := viewer.Exec(ctx, &guestbridge.ExecRequest{Argv: []string{"/bin/sh", "-c", "printf remote"}}, &stdout, nil); err != nil || code != 0 || stdout.String() != "remote" {
		t.Fatalf("Exec = %d %q, %v", code, stdout.String(), err)
	}

	// Closing the tunnel closes the browser's side and the attachment.
	if err := tunnel.Close(); err != nil {
		t.Fatal(err)
	}
	<-browser.closed
	waitGuestTest(ctx, t, "the closed tunnel's attachment", idle)

	// A viewer that vanishes without closing leaves nothing behind either.
	tunnelCtx, dropViewer := context.WithCancel(ctx)
	openTunnel(tunnelCtx)
	<-browser.connected
	dropViewer()
	<-browser.closed
	waitGuestTest(ctx, t, "the dropped tunnel's attachment", idle)

	// Calls that belong to the hosting Device are refused by the viewer's resource
	// and, for a viewer that bypasses it, by the hosting Device.
	direct := func(st *transport.SessionTransport) *guestbridge_host.Client {
		return guestbridge_host.NewClientWithRPC(srpc.NewClient(stream_srpc.NewOpenStreamFunc(
			st.GetChildBus(), s4wave_sandbox.GuestProtocolID(guestTestSpace, guestTestSandbox), st.GetPeerID(), hostSession.GetPeerID(), 0,
		)))
	}
	if _, err := direct(viewerSession).Ping(ctx, "direct"); err != nil {
		t.Fatalf("Ping over a direct stream: %v", err)
	}
	waitGuestTest(ctx, t, "the direct call's attachment", idle)
	opened := rt.opened.Load()
	for name, client := range map[string]*guestbridge_host.Client{"resource": viewer, "direct": direct(viewerSession)} {
		if err := client.MountTmpfs(ctx, "/etc", false); err == nil {
			t.Fatalf("%s: a remote viewer mounted over the guest", name)
		}
		if _, err := client.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{SpaceId: guestTestSpace, ServiceId: "s", MethodId: "m"}); err == nil {
			t.Fatalf("%s: a remote viewer used the host's Space access", name)
		}
	}

	// A peer outside the Space has a link but no guest.
	if _, err := direct(outsiderSession).Ping(ctx, "outsider"); err == nil {
		t.Fatal("a peer outside the Space reached the guest")
	}
	if got := rt.opened.Load(); got != opened || mounter.calls.Load() != 0 {
		t.Fatalf("refused calls attached %d times and mounted %d times", got-opened, mounter.calls.Load())
	}

	// Losing write access ends an open tunnel.
	tunnel = openTunnel(ctx)
	<-browser.connected
	revoked.Store(true)
	hostSession.Reauthorize(ctx)
	if _, _, err := tunnel.Recv(); err == nil {
		t.Fatal("the tunnel survived the loss of write access")
	}
	<-browser.closed
	waitGuestTest(ctx, t, "the revoked tunnel's attachment", idle)
	revoked.Store(false)

	// Stopping the sandbox ends an open tunnel, and no new one opens.
	tunnel = openTunnel(ctx)
	<-browser.connected
	setState(s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT)
	if _, _, err := tunnel.Recv(); err == nil {
		t.Fatal("the tunnel survived the sandbox")
	}
	<-browser.closed
	waitGuestTest(ctx, t, "the stopped sandbox's attachment", idle)

	// Once the next pass, which Run makes on its own, records the stop, the
	// viewer refuses a call at once instead of waiting for the Device.
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.TunnelCDP(ctx, browser.url); err == nil || ctx.Err() != nil {
		t.Fatalf("TunnelCDP to a stopped sandbox = %v, test context %v, want a refusal", err, ctx.Err())
	}
}
