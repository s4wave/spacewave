//go:build !tinygo && !js && !wasip1 && !windows

package s4wave_sandbox_reconciler

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	sandbox_kvmqemu "github.com/s4wave/spacewave/forge/sandbox/kvmqemu"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

const (
	// harnessMockRAMBytes is the synthetic VM RAM payload transferred over QMP
	// migrate / migrate-incoming in Phase 10 harness integration tests.
	harnessMockRAMBytes = 192 << 10
	// harnessIsolatedSpaceID is the designated throwaway test Space ID for
	// NETWORK_MODE_SPACE_ONLY verification.
	harnessIsolatedSpaceID = "01jtestspaceonly0000000000"
	// harnessWorkerKey is the Forge Worker object key used for capacity tests.
	harnessWorkerKey = "worker/app-harness-p10"
)

// harnessMountedTree records one mount performed by the guest GuestBridge server.
type harnessMountedTree struct {
	// target is the guest mountpoint path.
	target string
	// readOnly records whether the mount requested read-only access.
	readOnly bool
	// root is the served UnixFS handle, or nil for tmpfs.
	root *unixfs.FSHandle
	// unmounted closes when the guest unmounts this tree.
	unmounted chan struct{}
}

// Done never closes for the synthetic in-memory guest mount.
func (m *harnessMountedTree) Done() <-chan struct{} { return nil }

// Unmount signals that the guest detached this mount.
func (m *harnessMountedTree) Unmount() error {
	select {
	case <-m.unmounted:
	default:
		close(m.unmounted)
	}
	return nil
}

// harnessMounter captures mounts delivered over GuestBridge inside a test guest.
type harnessMounter struct {
	// mounts receives each mount in arrival order.
	mounts chan *harnessMountedTree
}

// MountUnixFS records a mounted UnixFS handle.
func (m *harnessMounter) MountUnixFS(_ context.Context, target string, root *unixfs.FSHandle, readOnly bool) (guest.Mounted, error) {
	mt := &harnessMountedTree{
		target:    target,
		readOnly:  readOnly,
		root:      root,
		unmounted: make(chan struct{}),
	}
	m.mounts <- mt
	return mt, nil
}

// MountTmpfs records a tmpfs mount.
func (m *harnessMounter) MountTmpfs(target string, readOnly bool) error {
	m.mounts <- &harnessMountedTree{
		target:    target,
		readOnly:  readOnly,
		unmounted: make(chan struct{}),
	}
	return nil
}

// harnessRuntimeStopper adapts a swappable kvm-qemu Runtime to forge_runtime.RuntimeStopper.
type harnessRuntimeStopper struct {
	// mtx guards rt during simulated daemon restarts.
	mtx sync.Mutex
	// rt is the active daemon Runtime.
	rt *sandbox_kvmqemu.Runtime
}

// StopRuntime stops res on the active daemon Runtime and reports confirmation.
func (s *harnessRuntimeStopper) StopRuntime(ctx context.Context, res *forge_runtime.Reservation) (bool, error) {
	s.mtx.Lock()
	rt := s.rt
	s.mtx.Unlock()
	receipt, err := rt.Stop(ctx, res.GetRuntime().GetId())
	return receipt.GetRuntimeStopped(), err
}

// swap replaces the active daemon Runtime to simulate a fresh daemon after restart.
func (s *harnessRuntimeStopper) swap(rt *sandbox_kvmqemu.Runtime) {
	s.mtx.Lock()
	s.rt = rt
	s.mtx.Unlock()
}

// harnessGuestEndpoint bundles one synthetic guest GuestBridge server, its
// mount recorder, and its guest-local loopback CDP browser.
type harnessGuestEndpoint struct {
	// socketPath is the private Unix socket serving GuestBridge.
	socketPath string
	// mounter records mounts delivered over GuestBridge.
	mounter *harnessMounter
	// browser is the guest-local loopback CDP WebSocket server.
	browser *fakeBrowser
	// browserPort is the numeric loopback port of browser.
	browserPort uint32
	// stop shuts down the guest listener and server.
	stop func()
}

// startHarnessGuestEndpoint starts a GuestBridge server with mount, SpaceScope,
// and loopback CDP browser support on socketPath.
func startHarnessGuestEndpoint(t *testing.T, socketPath, allowedSpaceID string) *harnessGuestEndpoint {
	// Start a loopback WebSocket browser endpoint and parse its TCP port.
	t.Helper()
	browser := startFakeBrowser(t)
	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(strings.Split(browser.url, "/devtools")[0], "ws://"))
	if err != nil {
		t.Fatalf("parse browser port: %v", err)
	}
	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		t.Fatalf("parse browser port uint: %v", err)
	}

	// Wire a GuestBridge server scoped to allowedSpaceID with UI and mount handlers.
	mounter := &harnessMounter{mounts: make(chan *harnessMountedTree, 8)}
	scope := guestbridge.NewSpaceScope(allowedSpaceID, nil, func(_ context.Context, serviceID, methodID string, payload []byte) ([]byte, error) {
		return []byte(allowedSpaceID + ":" + serviceID + "/" + methodID + ":" + string(payload)), nil
	})
	srv := guest.NewServer([]string{"/bin/sh"}, scope)
	srv.SetMounter(mounter)
	srv.SetUIBackend(&guest.UIBackend{Width: 64, Height: 48})
	ln, err := (&guestbridge.Address{Kind: guestbridge.TransportUnix, SocketPath: socketPath}).Listen()
	if err != nil {
		t.Fatalf("listen guestbridge socket %s: %v", socketPath, err)
	}

	// Serve guest connections until cleanup cancels the listener.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.ServeListener(ctx, ln)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			_ = ln.Close()
			<-done
			_ = srv.Close(context.Background())
		})
	}
	t.Cleanup(stop)
	return &harnessGuestEndpoint{
		socketPath:  socketPath,
		mounter:     mounter,
		browser:     browser,
		browserPort: uint32(portNum),
		stop:        stop,
	}
}

// writeHarnessQMPMockScript writes an executable wrapper invoking this test
// binary's TestHelperAppHarnessQMPMock subprocess.
func writeHarnessQMPMockScript(t *testing.T, dir string) string {
	// Resolve the running test binary and emit the wrapper script.
	t.Helper()
	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	scriptPath := filepath.Join(dir, "mock-harness-qemu.sh")
	script := "#!/bin/sh\n" +
		"export SPACEWAVE_MOCK_HARNESS_QEMU=1\n" +
		"exec \"" + testBin + "\" -test.run '^TestHelperAppHarnessQMPMock$' -- \"$@\"\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write mock qemu script: %v", err)
	}
	return scriptPath
}

// TestHelperAppHarnessQMPMock acts as a mock QEMU child process when
// SPACEWAVE_MOCK_HARNESS_QEMU=1, recording argv in serial.log and serving QMP
// stop, cont, migrate, migrate-incoming, and system_powerdown.
func TestHelperAppHarnessQMPMock(t *testing.T) {
	// Return immediately during normal go test execution.
	if os.Getenv("SPACEWAVE_MOCK_HARNESS_QEMU") != "1" {
		return
	}

	// Parse QEMU flags after "--" so pidfile, serial log, and qmp.sock match.
	args := os.Args
	if idx := slices.Index(args, "--"); idx >= 0 {
		args = args[idx+1:]
	}
	var qmpPath, pidPath, serialPath string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-qmp":
			if i+1 < len(args) {
				i++
				if rest, ok := strings.CutPrefix(args[i], "unix:"); ok {
					qmpPath, _, _ = strings.Cut(rest, ",")
				}
			}
		case "-pidfile":
			if i+1 < len(args) {
				i++
				pidPath = args[i]
			}
		case "-serial":
			if i+1 < len(args) {
				i++
				if rest, ok := strings.CutPrefix(args[i], "file:"); ok {
					serialPath = rest
				}
			}
		}
	}

	// Persist pidfile and record argv markers into serial.log.
	if pidPath != "" {
		_ = os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	appendSerial := func(line string) {
		_, _ = os.Stdout.WriteString(line + "\n")
		if serialPath == "" {
			return
		}
		f, err := os.OpenFile(serialPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}
	appendSerial("QEMU_ARGV:" + strings.Join(args, " "))

	// Serve QMP commands until system_powerdown, quit, or SIGKILL.
	_ = os.Remove(qmpPath)
	ln, err := net.Listen("unix", qmpPath)
	if err != nil {
		os.Exit(2)
	}
	defer ln.Close()
	for {
		conn, err := ln.Accept()
		if err != nil {
			os.Exit(0)
		}
		_, _ = conn.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9,"minor":0,"micro":0}}}}` + "\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			val, err := fastjson.ParseBytes(sc.Bytes())
			if err != nil {
				continue
			}
			switch string(val.GetStringBytes("execute")) {
			case "stop", "cont", "query-status":
				_, _ = conn.Write([]byte(`{"return":{"running":true,"status":"running"}}` + "\n"))
			case "migrate":
				sockPath := strings.TrimPrefix(string(val.GetStringBytes("arguments", "uri")), "unix:")
				ramHash, migErr := harnessSendSyntheticRAM(sockPath)
				if migErr != nil {
					_, _ = conn.Write([]byte(`{"error":{"class":"GenericError","desc":"migrate failed"}}` + "\n"))
					continue
				}
				appendSerial("QMP_MIGRATE_SENT:" + ramHash)
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			case "migrate-incoming":
				sockPath := strings.TrimPrefix(string(val.GetStringBytes("arguments", "uri")), "unix:")
				ramHash, recvErr := harnessRecvSyntheticRAM(sockPath)
				if recvErr != nil {
					_, _ = conn.Write([]byte(`{"error":{"class":"GenericError","desc":"migrate-incoming failed"}}` + "\n"))
					continue
				}
				appendSerial("QMP_MIGRATE_INCOMING_RECV:" + ramHash)
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			case "system_powerdown", "quit":
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
				_ = conn.Close()
				os.Exit(0)
			default:
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			}
		}
		_ = conn.Close()
	}
}

// harnessSendSyntheticRAM streams a deterministic synthetic RAM image to sockPath
// and returns its hex SHA-256 digest.
func harnessSendSyntheticRAM(sockPath string) (string, error) {
	// Dial the host migration listener and write deterministic RAM pages.
	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	payload := make([]byte, harnessMockRAMBytes)
	for i := range payload {
		payload[i] = byte((i*37 + 11) & 0xff)
	}
	sum := sha256.Sum256(payload)
	if _, err := conn.Write(payload); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}

// harnessRecvSyntheticRAM reads the incoming migration stream from sockPath and
// returns its hex SHA-256 digest.
func harnessRecvSyntheticRAM(sockPath string) (string, error) {
	// Dial the host restore listener and hash every received RAM byte.
	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	h := sha256.New()
	if _, err := io.Copy(h, conn); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// harnessShortDir creates a short directory under /tmp so Unix domain sockets
// stay comfortably beneath sun_path length limits.
func harnessShortDir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", prefix)
	if err != nil {
		t.Fatalf("MkdirTemp(%s): %v", prefix, err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// seedHarnessUnixFSAppBuild initializes a Space UnixFS object at objKey
// containing files and returns its committed root ref and object revision.
func seedHarnessUnixFSAppBuild(
	ctx context.Context,
	t *testing.T,
	le *logrus.Entry,
	ws world.WorldState,
	objKey string,
	files map[string]string,
) (*block.BlockRef, uint64) {
	// Initialize the UnixFS World object and write every app build file.
	t.Helper()
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", objKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now().UTC()); err != nil {
		t.Fatalf("FsInit(%s): %v", objKey, err)
	}
	cursor, _ := unixfs_world.NewFSCursorWithWriter(ctx, le, ws, objKey, unixfs_world.FSType_FSType_FS_NODE, "")
	defer cursor.Release()
	for name, body := range files {
		sandboxtest.MustWriteFile(t, ctx, cursor, name, body)
	}

	// Capture the committed root ref and revision for immutability assertions.
	obj, found, err := ws.GetObject(ctx, objKey)
	if err != nil || !found {
		t.Fatalf("GetObject(%s): found=%v err=%v", objKey, found, err)
	}
	defer world.ReleaseObjectState(obj)
	ref, rev, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatalf("GetRootRef(%s): %v", objKey, err)
	}
	return ref.GetRootRef().Clone(), rev
}

// readHarnessMountFile reads name through a guest-mounted UnixFS handle.
func readHarnessMountFile(ctx context.Context, mt *harnessMountedTree, name string) (string, error) {
	file, _, err := mt.root.LookupPath(ctx, name)
	if err != nil {
		return "", err
	}
	defer file.Release()
	buf := make([]byte, 1024)
	n, err := file.ReadAt(ctx, 0, buf)
	if n == 0 && err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}

// waitForHarnessFile polls briefly until path exists on disk or ctx cancels.
func waitForHarnessFile(ctx context.Context, t *testing.T, path string) {
	t.Helper()
	//gostyle:timer backoff
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s: %v", path, ctx.Err())
		case <-ticker.C:
		}
	}
}

// readHarnessPID reads the numeric QEMU PID from pidPath.
func readHarnessPID(t *testing.T, pidPath string) int {
	t.Helper()
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("read pidfile %s: %v", pidPath, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid pidfile %s: %q", pidPath, string(raw))
	}
	return pid
}

// waitHarnessPIDDead waits until pid no longer exists in the kernel process table.
func waitHarnessPIDDead(ctx context.Context, t *testing.T, pid int) {
	t.Helper()
	//gostyle:timer backoff
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("process %d still alive: %v", pid, err)
		case <-ticker.C:
		}
	}
}

// extractHarnessMarker returns the value following prefix on any line of text.
func extractHarnessMarker(t *testing.T, text, prefix string) string {
	t.Helper()
	for line := range strings.Lines(text) {
		if val, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			return val
		}
	}
	t.Fatalf("missing marker %q in serial log:\n%s", prefix, text)
	return ""
}

// setupHarnessCrossDevice sets up a hosting Device and authorized remote viewer
// Device over loopback UDP SessionTransports sharing a World testbed.
func setupHarnessCrossDevice(
	ctx context.Context,
	t *testing.T,
) (
	tb *world_testbed.Testbed,
	bucket *bucket_lookup.Cursor,
	hostBus *testbed.Testbed,
	hostSession *transport.SessionTransport,
	viewerBus *testbed.Testbed,
	viewerPeer peer.ID,
) {
	// Start hosting and remote viewer Devices with Space-writer stream admission.
	t.Helper()
	var viewerID peer.ID
	refuse := errors.New("not a space writer")
	hostBus, hostSession, hostAddr := startTestDevice(ctx, t, nil,
		transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return refuse }),
		transport.WithLinkAuthorizer(func(context.Context, peer.ID) error { return nil }),
		transport.WithSpaceWriterAuthorizer(func(_ context.Context, spaceID string, remote peer.ID) error {
			if spaceID != harnessIsolatedSpaceID || remote != viewerID {
				return refuse
			}
			return nil
		}),
	)
	peers := map[peer.ID]string{hostSession.GetPeerID(): hostAddr}
	admitAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	viewerBus, viewerSession, _ := startTestDevice(ctx, t, peers, admitAll)
	viewerID = viewerSession.GetPeerID()

	// Seed the World testbed, bucket cursor, and hosting Device object.
	tb = world_testbed.MustDefault(t, ctx)
	var err error
	bucket, err = tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatalf("BuildEmptyCursor: %v", err)
	}
	t.Cleanup(bucket.Release)
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		obj, err := tx.CreateObject(ctx, guestTestDevice, nil)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_device.Device{Label: "forge-host", PeerId: hostSession.GetPeerID().String()}, true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatalf("seed host device: %v", err)
	}
	return tb, bucket, hostBus, hostSession, viewerBus, viewerID
}

// TestAppHarnessIter2UnixFSAppMountNoInternetAndCDP verifies Phase 10 Iter 2:
// delivering a read-only Space UnixFS app build into a kvm-qemu guest with
// no-internet NETWORK_MODE_SPACE_ONLY enforcement, verifying read visibility,
// read-only immutability, single-Space RPC scoping, and cross-Device TunnelCDP.
func TestAppHarnessIter2UnixFSAppMountNoInternetAndCDP(t *testing.T) {
	// Set up cross-Device transport, World, and a Space UnixFS app build object.
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	tb, _, hostBus, hostSession, viewerBus, viewerID := setupHarnessCrossDevice(ctx, t)
	const appBuildKey = "fs/app-build"
	beforeRef, beforeRev := seedHarnessUnixFSAppBuild(ctx, t, le, tb.WorldState, appBuildKey, map[string]string{
		"index.html": "<!doctype html><html><body>Spacewave Test App</body></html>",
		"bundle.js":  "export const version = 'p10-iter2';",
	})

	// Configure a real kvm-qemu Runtime backed by our mock QEMU and GuestBridge.
	baseDir := harnessShortDir(t, "sw-p10-i2-")
	qemuPath := writeHarnessQMPMockScript(t, t.TempDir())
	bridgeSock := filepath.Join(baseDir, "guest.sock")
	guestEP := startHarnessGuestEndpoint(t, bridgeSock, harnessIsolatedSpaceID)
	hostPaths, err := sandbox_mountpolicy.NewHostPaths(baseDir)
	if err != nil {
		t.Fatalf("NewHostPaths: %v", err)
	}
	rt := sandbox_kvmqemu.NewRuntimeWithConfig(sandbox_kvmqemu.Config{
		BaseDir:   baseDir,
		HostPaths: hostPaths,
		ProbeHost: func() sandbox_kvmqemu.HostCapabilities {
			return sandbox_kvmqemu.HostCapabilities{GOOS: "linux", KVMAvailable: true, QemuPath: qemuPath}
		},
	})
	t.Cleanup(func() { _ = rt.StopAll(context.Background()) })

	// Verify NETWORK_MODE_ALLOWLIST and unscoped NETWORK_MODE_SPACE_ONLY fail closed.
	allowlistSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor:   forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:      forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST,
		NetworkAllowlist: []string{"example.com:443"},
		Entrypoint:       []string{"/init"},
		MilliCpu:         1000,
		MemoryBytes:      256 << 20,
		Backend:          &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{QemuPath: qemuPath}},
	}
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "deny-allowlist", Spec: allowlistSpec}); !errors.Is(err, forge_sandbox.ErrNetworkModeUnsupported) {
		t.Fatalf("Start(NETWORK_MODE_ALLOWLIST) = %v, want ErrNetworkModeUnsupported", err)
	}
	unscopedSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Backend:        &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{QemuPath: qemuPath}},
	}
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "deny-unscoped", Spec: unscopedSpec}); err == nil {
		t.Fatal("Start(unscoped NETWORK_MODE_SPACE_ONLY) succeeded, want error")
	}

	// Boot the sandbox through Reconciler with the read-only UnixFS app build mount.
	registry, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	rec := New(le, hostBus.Bus, tb.Engine, tb.WorldState, hostSession.GetPeerID(), harnessWorkerKey, guestTestDevice, registry, nil)
	rec.SetSpaceID(harnessIsolatedSpaceID)
	t.Cleanup(func() { rec.Close(context.Background()) })

	// Create and reconcile the app sandbox with read-only /app and SPACE_ONLY mode.
	const sbKey = "sandbox/app-iter2"
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: appBuildKey, Target: "/app", ReadOnly: true},
		},
		Entrypoint:         []string{"/init"},
		MilliCpu:           1000,
		MemoryBytes:        256 << 20,
		StopTimeoutSeconds: 4,
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
				QemuPath:          qemuPath,
				GuestBridgeSocket: bridgeSock,
				AllowedSpaceId:    harnessIsolatedSpaceID,
			},
		},
	}
	now := time.Now().UTC()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewCreateSandboxOp(sbKey, "App Iter2", spec, "", now), ""); err != nil {
		t.Fatalf("CreateSandboxOp: %v", err)
	}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(sbKey, stateBooting, "", false, now), ""); err != nil {
		t.Fatalf("SetSandboxStateOp(BOOTING): %v", err)
	}
	if _, err := rec.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(BOOTING): %v", err)
	}

	// Open cross-Device TunnelCDP from the remote viewer Device; Attach blocks
	// until the guest receives the /app UnixFS mount.
	viewerRes := s4wave_sandbox.NewSandboxResource(viewerBus.Bus, tb.WorldState, viewerID, harnessIsolatedSpaceID, sbKey)
	viewerRPC := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(viewerRes.GetMux())))
	viewerSvc := s4wave_sandbox.NewSRPCSandboxResourceServiceClient(viewerRPC)
	tunnel, err := s4wave_sandbox.DialCDPPort(ctx, viewerSvc, guestEP.browserPort, "/devtools/browser/app")
	if err != nil {
		t.Fatalf("DialCDPPort: %v", err)
	}
	<-guestEP.browser.connected

	// Verify QEMU launched with -nic none and zero host netdev (no internet).
	runtimeID := sanitizeSandboxRuntimeID(sbKey, 2)
	waitForHarnessFile(ctx, t, filepath.Join(baseDir, runtimeID, "qmp.sock"))
	serialBytes, err := rt.CrashLog(runtimeID)
	if err != nil {
		t.Fatalf("CrashLog: %v", err)
	}
	argv := extractHarnessMarker(t, string(serialBytes), "QEMU_ARGV:")
	if !strings.Contains(argv, "-nic none") || strings.Contains(argv, "-netdev") {
		t.Fatalf("NETWORK_MODE_SPACE_ONLY argv exposed host networking: %s", argv)
	}

	// Verify /app UnixFS mount visibility and read-only enforcement on the guest handle.
	var appMount *harnessMountedTree
	select {
	case appMount = <-guestEP.mounter.mounts:
	case <-ctx.Done():
		t.Fatalf("guest did not receive /app mount: %v", ctx.Err())
	}
	if appMount.target != "/app" || !appMount.readOnly {
		t.Fatalf("mount = (%q, ro=%v), want (/app, ro=true)", appMount.target, appMount.readOnly)
	}
	if got, err := readHarnessMountFile(ctx, appMount, "index.html"); err != nil || !strings.Contains(got, "Spacewave Test App") {
		t.Fatalf("/app/index.html = (%q, %v)", got, err)
	}
	if got, err := readHarnessMountFile(ctx, appMount, "bundle.js"); err != nil || !strings.Contains(got, "p10-iter2") {
		t.Fatalf("/app/bundle.js = (%q, %v)", got, err)
	}

	// Refuse writes to the read-only mount and confirm the Space object is unchanged.
	if err := appMount.root.MkdirAllPath(ctx, "tamper", 0o755, now); err == nil {
		t.Fatal("MkdirAllPath on read-only /app mount succeeded, want refusal")
	}
	if err := appMount.root.RemoveEntry(ctx, "index.html", now); err == nil {
		t.Fatal("RemoveEntry on read-only /app mount succeeded, want refusal")
	}
	afterObj, found, err := tb.WorldState.GetObject(ctx, appBuildKey)
	if err != nil || !found {
		t.Fatalf("GetObject(%s) after read-only check: found=%v err=%v", appBuildKey, found, err)
	}
	afterRef, afterRev, err := afterObj.GetRootRef(ctx)
	world.ReleaseObjectState(afterObj)
	if err != nil || afterRev != beforeRev || !afterRef.GetRootRef().EqualVT(beforeRef) {
		t.Fatalf("Space UnixFS build object mutated: rev %d->%d ref %v->%v", beforeRev, afterRev, beforeRef, afterRef)
	}

	// Verify single-Space RPC isolation on the host-attached GuestBridge.
	attachSess, err := rt.Attach(ctx, runtimeID, &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_GUEST_BRIDGE,
	})
	if err != nil {
		t.Fatalf("Attach(GUEST_BRIDGE): %v", err)
	}
	if attachSess.CloseAttachment != nil {
		defer func() { _ = attachSess.CloseAttachment() }()
	}
	bridgeRPC := guestbridge.NewSRPCGuestBridgeServiceClient(attachSess.GuestClient)
	okResp, err := bridgeRPC.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{
		SpaceId:   harnessIsolatedSpaceID,
		ServiceId: "test.svc",
		MethodId:  "Ping",
		Payload:   []byte("hello"),
	})
	if err != nil || string(okResp.GetPayload()) != harnessIsolatedSpaceID+":test.svc/Ping:hello" {
		t.Fatalf("ForwardSpaceRPC(allowed) = (%q, %v)", string(okResp.GetPayload()), err)
	}
	if _, err := bridgeRPC.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{
		SpaceId:   "01jotheruserspace000000000",
		ServiceId: "test.svc",
		MethodId:  "Ping",
	}); err == nil || !strings.Contains(err.Error(), guestbridge.ErrSpaceScopeDenied.Error()) {
		t.Fatalf("ForwardSpaceRPC(other space) = %v, want ErrSpaceScopeDenied", err)
	}

	// Verify bidirectional cross-Device CDP messaging to the guest browser.
	cdpMsg := []byte(`{"id":1,"method":"Runtime.evaluate","params":{"expression":"location.href"}}`)
	if err := tunnel.Send(cdpMsg, false); err != nil {
		t.Fatalf("tunnel.Send: %v", err)
	}
	gotCDP, isBin, err := tunnel.Recv()
	if err != nil || isBin || !bytes.Equal(gotCDP, cdpMsg) {
		t.Fatalf("tunnel.Recv = (%q, %v, %v), want %q", gotCDP, isBin, err, cdpMsg)
	}

	// Stop the sandbox cleanly and verify mount teardown and tunnel close.
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(sbKey, stateDormant, "", false, now.Add(time.Second)), ""); err != nil {
		t.Fatalf("SetSandboxStateOp(DORMANT): %v", err)
	}
	if _, err := rec.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(DORMANT): %v", err)
	}
	select {
	case <-appMount.unmounted:
	case <-ctx.Done():
		t.Fatalf("/app mount did not unmount on stop: %v", ctx.Err())
	}
	<-guestEP.browser.closed
	if _, _, err := tunnel.Recv(); err == nil {
		t.Fatal("tunnel remained open after sandbox stopped")
	}
}

// TestAppHarnessIter3And4ConcurrentRestoreAndThreeFailureModes verifies:
//   - Iter 3: restoring one SandboxCheckpoint into 3 concurrent isolated
//     sandboxes under WorldRuntimeAdmission reservations, measuring exact
//     per-sandbox restore time and memory footprint, verifying CoW write
//     isolation and concurrent cross-Device TunnelCDP across all 3.
//   - Iter 4: canceling #1, crashing #2 (SIGKILL), and restarting the daemon
//     mid-walk during #3, confirming all 3 sandboxes stop, all CDP tunnels
//     drain, all QEMU processes exit, and zero capacity reservations leak.
func TestAppHarnessIter3And4ConcurrentRestoreAndThreeFailureModes(t *testing.T) {
	// Set up cross-Device transports, Hydra/World testbed, and read-only app build.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	tb, bucket, hostBus, hostSession, viewerBus, viewerID := setupHarnessCrossDevice(ctx, t)
	const appBuildKey = "fs/app-build-p10"
	seedHarnessUnixFSAppBuild(ctx, t, le, tb.WorldState, appBuildKey, map[string]string{
		"index.html": "<html>p10-checkpoint-app</html>",
	})
	baseRoot := sandboxtest.TarRoot(t, map[string]string{"base.txt": "base-os"})
	t.Cleanup(baseRoot.Release)

	// Boot a source sandbox and capture one immutable SandboxCheckpoint with QMP RAM.
	baseDir := harnessShortDir(t, "sw-p10-i34-")
	qemuPath := writeHarnessQMPMockScript(t, t.TempDir())
	hostPaths, err := sandbox_mountpolicy.NewHostPaths(baseDir)
	if err != nil {
		t.Fatalf("NewHostPaths: %v", err)
	}
	rtCfg := sandbox_kvmqemu.Config{
		BaseDir:   baseDir,
		HostPaths: hostPaths,
		ProbeHost: func() sandbox_kvmqemu.HostCapabilities {
			return sandbox_kvmqemu.HostCapabilities{GOOS: "linux", KVMAvailable: true, QemuPath: qemuPath}
		},
		CheckpointStore: &checkpoint.Store{
			WorldEngine:    tb.Engine,
			BlockStore:     bucket.GetBlockStore(),
			BucketTemplate: bucket,
			RAMChunkSize:   64 << 10,
		},
	}
	sourceRT := sandbox_kvmqemu.NewRuntimeWithConfig(rtCfg)
	t.Cleanup(func() { _ = sourceRT.StopAll(context.Background()) })
	sourceSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:        forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		Entrypoint:         []string{"/init"},
		MilliCpu:           1000,
		MemoryBytes:        256 << 20,
		StopTimeoutSeconds: 4,
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
				QemuPath:       qemuPath,
				AllowedSpaceId: harnessIsolatedSpaceID,
			},
		},
	}
	if _, err := sourceRT.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:  "source-cp",
		SpaceID:    harnessIsolatedSpaceID,
		RootCursor: baseRoot,
		Spec:       sourceSpec,
	}); err != nil {
		t.Fatalf("Start(source-cp): %v", err)
	}

	// Snapshot the running source VM, record its RAM digest, and stop the source.
	waitForHarnessFile(ctx, t, filepath.Join(baseDir, "source-cp", "qmp.sock"))
	snapRes, err := sourceRT.Snapshot(ctx, "source-cp")
	if err != nil {
		t.Fatalf("Snapshot(source-cp): %v", err)
	}
	srcSerial, err := sourceRT.CrashLog("source-cp")
	if err != nil {
		t.Fatalf("CrashLog(source-cp): %v", err)
	}
	wantRAMHash := extractHarnessMarker(t, string(srcSerial), "QMP_MIGRATE_SENT:")
	if _, err := sourceRT.Stop(ctx, "source-cp"); err != nil {
		t.Fatalf("Stop(source-cp): %v", err)
	}
	cpObj, err := checkpoint.LoadCheckpoint(ctx, tb.Engine, snapRes.CheckpointKey)
	if err != nil {
		t.Fatalf("LoadCheckpoint(%s): %v", snapRes.CheckpointKey, err)
	}

	// Open the Forge capacity ledger with room for exactly 3 concurrent sandboxes.
	const count = 3
	daemon1RT := sandbox_kvmqemu.NewRuntimeWithConfig(rtCfg)
	t.Cleanup(func() { _ = daemon1RT.StopAll(context.Background()) })
	stopper := &harnessRuntimeStopper{rt: daemon1RT}
	ledger := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, stopper, time.Minute, time.Minute)
	claim := forge_runtime.WorkerClaimRef{DeviceObjectKey: guestTestDevice, ClaimID: "daemon-1"}
	capacity, err := ledger.ClaimWorkerCapacity(ctx, harnessWorkerKey, claim)
	if err != nil {
		t.Fatalf("ClaimWorkerCapacity: %v", err)
	}
	epoch := capacity.GetOwnerEpoch()
	if _, err := ledger.ObserveWorker(ctx, harnessWorkerKey, claim, epoch,
		count*1000, count*(256<<20), []string{forge_sandbox.BackendKvmQemu}, nil); err != nil {
		t.Fatalf("ObserveWorker: %v", err)
	}

	// Start Daemon 1 Reconciler and create 3 sandboxes sharing the single checkpoint.
	reg1, err := forge_sandbox.NewRegistry(ctx, daemon1RT)
	if err != nil {
		t.Fatalf("NewRegistry(daemon1): %v", err)
	}
	rec1 := New(le, hostBus.Bus, tb.Engine, tb.WorldState, hostSession.GetPeerID(), harnessWorkerKey, guestTestDevice, reg1, nil)
	rec1.SetSpaceID(harnessIsolatedSpaceID)
	t.Cleanup(func() { rec1.Close(context.Background()) })

	// Reserve capacity and seed all 3 sandbox objects requesting RESTORING.
	type walkSlot struct {
		objKey      string
		runtimeID   string
		guestEP     *harnessGuestEndpoint
		reservation *forge_runtime.Reservation
		tunnel      *guestbridge_host.CDPTunnel
		restoreDur  time.Duration
		pid         int
	}
	slots := make([]*walkSlot, count)
	now := time.Now().UTC()
	for i := range count {
		// Reserve and activate one capacity slot per sandbox.
		objKey := "sandbox/walk-" + strconv.Itoa(i+1)
		runtimeID := sanitizeSandboxRuntimeID(objKey, 2)
		sockPath := filepath.Join(baseDir, "g-"+strconv.Itoa(i+1)+".sock")
		guestEP := startHarnessGuestEndpoint(t, sockPath, harnessIsolatedSpaceID)
		res, err := ledger.ReserveForClaim(ctx, harnessWorkerKey, "exec/"+objKey, &forge_runtime.ResourceRequest{
			MilliCpu: 1000, MemoryBytes: 256 << 20, Backend: forge_sandbox.BackendKvmQemu,
		}, claim, epoch)
		if err != nil {
			t.Fatalf("Reserve(%s): %v", objKey, err)
		}
		res, err = ledger.ActivateForClaim(ctx, res.ObjectKey(), &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendKvmQemu, Id: runtimeID,
		}, claim, epoch)
		if err != nil {
			t.Fatalf("Activate(%s): %v", objKey, err)
		}

		// Create the Sandbox World object requesting RESTORING from snapRes.
		sbSpec := &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			Mounts: []*forge_sandbox.Mount{
				{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: appBuildKey, Target: "/app", ReadOnly: true},
			},
			Entrypoint:         []string{"/init"},
			MilliCpu:           1000,
			MemoryBytes:        256 << 20,
			CheckpointBase:     snapRes.CheckpointKey,
			StopTimeoutSeconds: 4,
			Backend: &forge_sandbox.SandboxSpec_KvmQemu{
				KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
					QemuPath:          qemuPath,
					GuestBridgeSocket: sockPath,
					AllowedSpaceId:    harnessIsolatedSpaceID,
				},
			},
		}
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewCreateSandboxOp(objKey, "Walk "+strconv.Itoa(i+1), sbSpec, snapRes.CheckpointKey, now), ""); err != nil {
			t.Fatalf("CreateSandboxOp(%s): %v", objKey, err)
		}
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING, snapRes.CheckpointKey, false, now), ""); err != nil {
			t.Fatalf("SetSandboxStateOp(%s, RESTORING): %v", objKey, err)
		}
		slots[i] = &walkSlot{
			objKey:      objKey,
			runtimeID:   runtimeID,
			guestEP:     guestEP,
			reservation: res,
		}
	}

	// Verify a 4th reservation is refused while all 3 sandboxes hold capacity.
	if _, err := ledger.ReserveForClaim(ctx, harnessWorkerKey, "exec/sandbox/walk-4", &forge_runtime.ResourceRequest{
		MilliCpu: 1000, MemoryBytes: 256 << 20, Backend: forge_sandbox.BackendKvmQemu,
	}, claim, epoch); !errors.Is(err, forge_runtime.ErrCapacityExhausted) {
		t.Fatalf("4th Reserve = %v, want ErrCapacityExhausted", err)
	}

	// Reconcile all 3 restores from the single checkpoint and record timing and memory.
	var memBefore, memAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&memBefore)
	restoreAllStart := time.Now()
	if _, err := rec1.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(restore 3): %v", err)
	}
	restoreAllDur := time.Since(restoreAllStart)
	runtime.GC()
	runtime.ReadMemStats(&memAfter)
	t.Logf("Iter3 reconciler restored %d sandboxes from %s in %s; ram_uncompressed=%dB ram_compressed=%dB heap_delta=%dKiB total_alloc=%dKiB",
		count, snapRes.CheckpointKey, restoreAllDur.Round(time.Millisecond),
		cpObj.GetVmStateManifest().GetTotalUncompressedSize(),
		cpObj.GetVmStateManifest().GetTotalCompressedSize(),
		(int64(memAfter.HeapAlloc)-int64(memBefore.HeapAlloc))>>10,
		(memAfter.TotalAlloc-memBefore.TotalAlloc)>>10,
	)

	// Verify CoW overlay write isolation across 3 concurrent branches restored from
	// the exact same OverlayRootRef without mutating siblings or the checkpoint.
	branches := make([]*checkpoint.OverlayCheckpoint, count)
	for i := range count {
		branchStart := time.Now()
		ov, err := checkpoint.RestoreOverlay(ctx, baseRoot, bucket, cpObj.GetOverlayRootRef())
		if err != nil {
			t.Fatalf("RestoreOverlay(%d): %v", i, err)
		}
		slots[i].restoreDur = time.Since(branchStart)
		t.Cleanup(ov.Release)
		branches[i] = ov
	}
	writeErrs := make([]error, count)
	var writeWG sync.WaitGroup
	for i := range count {
		writeWG.Go(func() {
			tag := "walk-" + strconv.Itoa(i+1)
			if writeErrs[i] = sandboxtest.WriteFile(ctx, branches[i].Cursor(), "walk.txt", tag); writeErrs[i] == nil {
				writeErrs[i] = sandboxtest.WriteFile(ctx, branches[i].Cursor(), tag+".only", "private-"+tag)
			}
		})
	}
	writeWG.Wait()
	if err := stderrors.Join(writeErrs...); err != nil {
		t.Fatalf("concurrent overlay writes: %v", err)
	}

	// Confirm every branch kept its own writes and the base checkpoint stayed clean.
	for i := range count {
		want := "walk-" + strconv.Itoa(i+1)
		if got := sandboxtest.MustReadFile(t, ctx, branches[i].Cursor(), "walk.txt"); got != want {
			t.Fatalf("branch %d walk.txt = %q, want %q", i, got, want)
		}
		for j := range count {
			_, err := sandboxtest.ReadFile(ctx, branches[i].Cursor(), "walk-"+strconv.Itoa(j+1)+".only")
			if (err == nil) != (i == j) {
				t.Fatalf("branch %d reading branch %d private file: %v", i, j, err)
			}
		}
	}
	freshOverlay, err := checkpoint.RestoreOverlay(ctx, baseRoot, bucket, cpObj.GetOverlayRootRef())
	if err != nil {
		t.Fatalf("RestoreOverlay(fresh): %v", err)
	}
	defer freshOverlay.Release()
	if _, err := sandboxtest.ReadFile(ctx, freshOverlay.Cursor(), "walk.txt"); err == nil {
		t.Fatal("branch mutation leaked into base checkpoint overlay")
	}

	// Open concurrent cross-Device TunnelCDP sessions to all 3 restored sandboxes
	// and verify QMP RAM hashes and simultaneous CDP message exchange.
	cdpErrs := make([]error, count)
	var cdpWG sync.WaitGroup
	for i, s := range slots {
		sbObj, sbErr := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, s.objKey)
		if sbErr != nil || sbObj.GetObservedState() != stateRunning {
			t.Fatalf("%s observed=%v errMsg=%q lookupErr=%v, want RUNNING", s.objKey, sbObj.GetObservedState(), sbObj.GetErrorMessage(), sbErr)
		}
		// Verify RAM hash, record QEMU PID, and dial cross-Device TunnelCDP.
		serial, err := daemon1RT.CrashLog(s.runtimeID)
		if err != nil {
			t.Fatalf("CrashLog(%s): %v", s.runtimeID, err)
		}
		if gotHash := extractHarnessMarker(t, string(serial), "QMP_MIGRATE_INCOMING_RECV:"); gotHash != wantRAMHash {
			t.Fatalf("%s RAM hash = %s, want %s", s.objKey, gotHash, wantRAMHash)
		}
		s.pid = readHarnessPID(t, filepath.Join(baseDir, s.runtimeID, "qemu.pid"))
		t.Logf("Iter3 sandbox %s: pid=%d overlay_branch_restore=%s reserved_mem=%dB",
			s.objKey, s.pid, s.restoreDur, 256<<20)

		// Dial TunnelCDP from the remote viewer Device and exchange a distinct payload.
		viewerRes := s4wave_sandbox.NewSandboxResource(viewerBus.Bus, tb.WorldState, viewerID, harnessIsolatedSpaceID, s.objKey)
		viewerSvc := s4wave_sandbox.NewSRPCSandboxResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(viewerRes.GetMux()))))
		tunnel, err := s4wave_sandbox.DialCDPPort(ctx, viewerSvc, s.guestEP.browserPort, "/devtools/browser/"+strconv.Itoa(i+1))
		if err != nil {
			t.Fatalf("DialCDPPort(%s): %v", s.objKey, err)
		}
		<-s.guestEP.browser.connected
		s.tunnel = tunnel
		cdpWG.Go(func() {
			msg := []byte(`{"id":` + strconv.Itoa(i+1) + `,"sandbox":"` + s.objKey + `"}`)
			if err := s.tunnel.Send(msg, false); err != nil {
				cdpErrs[i] = err
				return
			}
			got, isBin, err := s.tunnel.Recv()
			if err != nil || isBin || !bytes.Equal(got, msg) {
				cdpErrs[i] = errors.Errorf("%s CDP echo mismatch: got=%q bin=%v err=%v", s.objKey, got, isBin, err)
			}
		})
	}
	cdpWG.Wait()
	if err := stderrors.Join(cdpErrs...); err != nil {
		t.Fatalf("concurrent TunnelCDP across 3 sandboxes: %v", err)
	}

	// Iter 4 Mode #1: Clean caller cancel of Sandbox #1 drains TunnelCDP,
	// stops QEMU #1, transitions World to DORMANT, and releases reservation #1.
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(slots[0].objKey, stateDormant, "", false, now.Add(time.Second)), ""); err != nil {
		t.Fatalf("SetSandboxStateOp(walk-1, DORMANT): %v", err)
	}
	if _, err := rec1.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(cancel walk-1): %v", err)
	}
	<-slots[0].guestEP.browser.closed
	if _, _, err := slots[0].tunnel.Recv(); err == nil {
		t.Fatal("walk-1 CDP tunnel stayed open after clean cancel")
	}
	waitHarnessPIDDead(ctx, t, slots[0].pid)
	if receipt, err := ledger.StopAndRelease(ctx, claim, epoch, slots[0].reservation.ObjectKey(), slots[0].reservation.GetGeneration()); err != nil || !receipt.GetRuntimeStopped() || !receipt.GetCapacityReleased() {
		t.Fatalf("StopAndRelease(walk-1) = %+v, %v", receipt, err)
	}
	sb1, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, slots[0].objKey)
	if err != nil || sb1.GetObservedState() != stateDormant {
		t.Fatalf("walk-1 observed_state = %v (err=%v), want DORMANT", sb1.GetObservedState(), err)
	}

	// Iter 4 Mode #2: Abnormal guest crash (SIGKILL) of Sandbox #2 triggers watchExit,
	// drains TunnelCDP #2, transitions World to FAILED, and releases reservation #2.
	if err := syscall.Kill(slots[1].pid, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL walk-2 pid %d: %v", slots[1].pid, err)
	}
	waitHarnessPIDDead(ctx, t, slots[1].pid)
	<-slots[1].guestEP.browser.closed
	if _, _, err := slots[1].tunnel.Recv(); err == nil {
		t.Fatal("walk-2 CDP tunnel stayed open after guest SIGKILL")
	}
	waitGuestTest(ctx, t, "walk-2 FAILED observation", func() bool {
		sb, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, slots[1].objKey)
		return err == nil && sb.GetObservedState() == stateFailed
	})
	if receipt, err := ledger.StopAndRelease(ctx, claim, epoch, slots[1].reservation.ObjectKey(), slots[1].reservation.GetGeneration()); err != nil || !receipt.GetRuntimeStopped() || !receipt.GetCapacityReleased() {
		t.Fatalf("StopAndRelease(walk-2) = %+v, %v", receipt, err)
	}

	// Iter 4 Mode #3: Daemon restart mid-walk during Sandbox #3 abandons Daemon 1
	// without Close while QEMU #3 runs; Daemon 2 reaps Sandbox #3 and releases capacity.
	if err := syscall.Kill(slots[2].pid, 0); err != nil {
		t.Fatalf("walk-3 pid %d exited prematurely before daemon restart: %v", slots[2].pid, err)
	}
	daemon2RT := sandbox_kvmqemu.NewRuntimeWithConfig(rtCfg)
	t.Cleanup(func() { _ = daemon2RT.StopAll(context.Background()) })
	stopper.swap(daemon2RT)
	reg2, err := forge_sandbox.NewRegistry(ctx, daemon2RT)
	if err != nil {
		t.Fatalf("NewRegistry(daemon2): %v", err)
	}
	rec2 := New(le, nil, tb.Engine, tb.WorldState, hostSession.GetPeerID(), harnessWorkerKey, guestTestDevice, reg2, nil)
	rec2.SetSpaceID(harnessIsolatedSpaceID)
	t.Cleanup(func() { rec2.Close(context.Background()) })

	// Reap the orphaned local observation and drain all Worker reservations on Daemon 2.
	if _, err := rec2.ReconcilePass(ctx); err != nil {
		t.Fatalf("daemon2 ReconcilePass(orphan walk-3): %v", err)
	}
	if denied, err := ledger.StopWorkerReservations(ctx, harnessWorkerKey, claim, epoch); denied != nil || err != nil {
		t.Fatalf("daemon2 StopWorkerReservations = %v, %v", denied, err)
	}
	waitHarnessPIDDead(ctx, t, slots[2].pid)
	sb3, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, slots[2].objKey)
	if err != nil || sb3.GetObservedState() != stateFailed {
		t.Fatalf("walk-3 observed_state after daemon restart = %v (err=%v), want FAILED", sb3.GetObservedState(), err)
	}

	// Verify zero leaked Worker reservations after all 3 failure modes complete.
	if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		capState, err := forge_runtime.LookupWorkerCapacity(ctx, ws, harnessWorkerKey)
		if err != nil {
			return err
		}
		if capState.GetMilliCpuReserved() != 0 || capState.GetMemoryBytesReserved() != 0 || capState.GetActiveRuntimeReservations() != 0 {
			return errors.Errorf("leaked capacity: cpu=%d mem=%d runtimes=%d",
				capState.GetMilliCpuReserved(), capState.GetMemoryBytesReserved(), capState.GetActiveRuntimeReservations())
		}
		return nil
	}); err != nil {
		t.Fatalf("capacity ledger leak check: %v", err)
	}
}
