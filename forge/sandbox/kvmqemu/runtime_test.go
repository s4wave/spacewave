package sandbox_kvmqemu_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs/plan9fs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_kvmqemu "github.com/s4wave/spacewave/forge/sandbox/kvmqemu"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
)

// TestBuildLaunchPlanSpacewaveOSAndPlan9FS verifies Spacewave OS (s4fs-kmod)
// and stock kernel (plan9fs / virtio-9p) QEMU argv construction, strict
// network isolation, and fail-closed KVM/desktop-lock enforcement.
func TestBuildLaunchPlanSpacewaveOSAndPlan9FS(t *testing.T) {
	// Verify Spacewave OS primary guest argv with s4fs-kmod and NET_NONE.
	hostReady := sandbox_kvmqemu.HostCapabilities{
		GOOS:         "linux",
		KVMAvailable: true,
		QemuPath:     "/usr/bin/qemu-system-x86_64",
		NestedKVM:    true,
	}
	dir := t.TempDir()
	osReq := &forge_sandbox.StartRequest{
		RuntimeID: "vm-spacewave-1",
		SpaceID:   "space-1",
		Spec: &forge_sandbox.SandboxSpec{
			Root: &forge_sandbox.SandboxRoot{
				Source: &forge_sandbox.SandboxRoot_OsRelease{
					OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/release/1"},
				},
			},
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Entrypoint:     []string{"/init"},
			MilliCpu:       2000,
			MemoryBytes:    1024 << 20,
			Backend: &forge_sandbox.SandboxSpec_KvmQemu{
				KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
					KernelPath:    "/boot/bzImage",
					InitramfsPath: "/boot/rootfs.cpio.lz4",
					DiskPath:      "/var/lib/disk.img",
				},
			},
		},
	}
	plan, err := sandbox_kvmqemu.BuildLaunchPlan(osReq, dir, hostReady)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(Spacewave OS): %v", err)
	}
	if plan.MountTransport != sandbox_kvmqemu.MountTransportS4FS {
		t.Fatalf("MountTransport = %q, want %q", plan.MountTransport, sandbox_kvmqemu.MountTransportS4FS)
	}
	joined := strings.Join(plan.Args, " ")
	for _, want := range []string{
		"-machine accel=kvm",
		"-cpu host",
		"-smp 2",
		"-m 1024",
		"-qmp unix:" + filepath.Join(dir, "qmp.sock"),
		"-pidfile " + filepath.Join(dir, "qemu.pid"),
		"-serial file:" + filepath.Join(dir, "serial.log"),
		"org.spacewave.s4fs",
		"vhost-vsock-pci",
		"-nic none",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Spacewave OS QEMU argv missing %q:\n%s", want, joined)
		}
	}

	// Verify stock Linux kernel plan9fs (virtio-9p) fallback and NET_SPACE_ONLY
	// with zero host networking.
	p9Req := &forge_sandbox.StartRequest{
		RuntimeID: "vm-stock-plan9",
		SpaceID:   "space-throwaway",
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			Entrypoint:     []string{"/bin/sh"},
			MilliCpu:       1000,
			MemoryBytes:    512 << 20,
			Backend: &forge_sandbox.SandboxSpec_KvmQemu{
				KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
					KernelPath:     "/boot/vmlinuz-stock",
					UsePlan9Fs:     true,
					AllowedSpaceId: "space-throwaway",
				},
			},
		},
	}
	p9Plan, err := sandbox_kvmqemu.BuildLaunchPlan(p9Req, dir, hostReady)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(plan9fs): %v", err)
	}
	if p9Plan.MountTransport != sandbox_kvmqemu.MountTransportPlan9FS {
		t.Fatalf("MountTransport = %q, want %q", p9Plan.MountTransport, sandbox_kvmqemu.MountTransportPlan9FS)
	}
	p9Joined := strings.Join(p9Plan.Args, " ")
	if !strings.Contains(p9Joined, "rootfstype=9p") || !strings.Contains(p9Joined, "org.spacewave.plan9fs") {
		t.Fatalf("plan9fs argv missing 9p wiring:\n%s", p9Joined)
	}
	if !strings.Contains(p9Joined, "-nic none") || strings.Contains(p9Joined, "-netdev") {
		t.Fatalf("NET_SPACE_ONLY must not expose host netdev:\n%s", p9Joined)
	}

	// Verify NETWORK_MODE_SPACE_ONLY fails closed without an allowed Space ID.
	unscopedReq := *p9Req
	unscopedReq.SpaceID = ""
	unscopedReq.Spec = p9Req.Spec.CloneVT()
	unscopedReq.Spec.GetKvmQemu().AllowedSpaceId = ""
	if _, err := sandbox_kvmqemu.BuildLaunchPlan(&unscopedReq, dir, hostReady); err == nil {
		t.Fatal("BuildLaunchPlan(NETWORK_MODE_SPACE_ONLY without space id) succeeded, want error")
	}

	// Verify a Git worktree is refused instead of left out.
	gitReq := *p9Req
	gitReq.Spec = p9Req.Spec.CloneVT()
	gitReq.Spec.Mounts = []*forge_sandbox.Mount{{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: "repo/worktree", Target: "/work/.git"}}
	if _, err := sandbox_kvmqemu.BuildLaunchPlan(&gitReq, dir, hostReady); !errors.Is(err, forge_sandbox.ErrCapabilitiesUnmet) {
		t.Fatalf("BuildLaunchPlan with a Git mount returned %v, want ErrCapabilitiesUnmet", err)
	}

	// Verify the same refusal covers a mount the Worker added.
	workerReq := *p9Req
	workerReq.WorkerMounts = gitReq.Spec.GetMounts()
	if _, err := sandbox_kvmqemu.BuildLaunchPlan(&workerReq, dir, hostReady); !errors.Is(err, forge_sandbox.ErrCapabilitiesUnmet) {
		t.Fatalf("BuildLaunchPlan with a Worker's Git mount returned %v, want ErrCapabilitiesUnmet", err)
	}

	// A host root reaches the guest read-only.
	rootReq := *p9Req
	rootReq.Spec = p9Req.Spec.CloneVT()
	rootReq.Spec.Root = &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Host{Host: &forge_sandbox.HostRoot{HostPath: "/srv/root"}}}
	rootPlan, err := sandbox_kvmqemu.BuildLaunchPlan(&rootReq, dir, hostReady)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(host root): %v", err)
	}
	if want := "local,id=s4fs_root,path=/srv/root,security_model=mapped-xattr,readonly=on"; !slices.Contains(rootPlan.Args, want) {
		t.Fatalf("host root QEMU argv missing %q:\n%q", want, rootPlan.Args)
	}

	// A comma in any host path stays part of that path in QEMU's option lists.
	commaReq := rootReq
	commaReq.Spec = rootReq.Spec.CloneVT()
	commaReq.Spec.GetRoot().GetHost().HostPath = "/srv/r,path=."
	commaReq.Spec.GetKvmQemu().DiskPath = "/srv/d,format=qcow2"
	commaReq.Spec.GetKvmQemu().ConfigDiskPath = "/srv/c,snapshot=on"
	commaReq.Spec.GetKvmQemu().GuestBridgeSocket = "/srv/b,server=off"
	commaPlan, err := sandbox_kvmqemu.BuildLaunchPlan(&commaReq, "/run/v,m", hostReady)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(commas): %v", err)
	}
	for _, want := range []string{
		"local,id=s4fs_root,path=/srv/r,,path=.,security_model=mapped-xattr,readonly=on",
		"file=/srv/d,,format=qcow2,format=raw,if=virtio,cache=none",
		"file=/srv/c,,snapshot=on,format=raw,if=virtio,cache=none",
		"socket,id=guestbridge,path=/srv/b,,server=off,server=on,wait=off",
		"unix:/run/v,,m/qmp.sock,server=on,wait=off",
	} {
		if !slices.Contains(commaPlan.Args, want) {
			t.Errorf("QEMU argv missing %q:\n%q", want, commaPlan.Args)
		}
	}

	// Verify fail-closed refusal when /dev/kvm is unavailable (zero silent downgrade).
	noKVM := hostReady
	noKVM.KVMAvailable = false
	if _, err := sandbox_kvmqemu.BuildLaunchPlan(osReq, dir, noKVM); !errors.Is(err, forge_sandbox.ErrBackendUnavailable) {
		t.Fatalf("expected ErrBackendUnavailable without /dev/kvm, got %v", err)
	}

	// Verify fail-closed refusal when desktop host lock is active.
	locked := hostReady
	locked.DesktopLocked = true
	locked.DesktopLockReason = "thumper desktop active"
	if _, err := sandbox_kvmqemu.BuildLaunchPlan(osReq, dir, locked); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied under desktop host lock, got %v", err)
	}
}

// TestBuildLaunchPlanRefusesAllowlist verifies a spec that asks for an egress
// allowlist fails instead of booting a guest without it.
func TestBuildLaunchPlanRefusesAllowlist(t *testing.T) {
	_, err := sandbox_kvmqemu.BuildLaunchPlan(&forge_sandbox.StartRequest{
		RuntimeID: "vm-refused",
		SpaceID:   "space-1",
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor:   forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
			NetworkMode:      forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST,
			NetworkAllowlist: []string{"example.com:443"},
			Entrypoint:       []string{"/init"},
			MilliCpu:         1000,
			MemoryBytes:      256 << 20,
			Backend: &forge_sandbox.SandboxSpec_KvmQemu{
				KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
					KernelPath:    "/boot/bzImage",
					InitramfsPath: "/boot/rootfs.cpio.lz4",
				},
			},
		},
	}, t.TempDir(), sandbox_kvmqemu.HostCapabilities{
		GOOS:         "linux",
		KVMAvailable: true,
		QemuPath:     "/usr/bin/qemu-system-x86_64",
	})
	if !errors.Is(err, forge_sandbox.ErrNetworkModeUnsupported) {
		t.Fatalf("BuildLaunchPlan error = %v, want ErrNetworkModeUnsupported", err)
	}
}

// TestRuntimePolicyAndABIFence verifies DevicePolicy denial and strict
// checkpoint ABI mismatch rejection on Restore.
func TestRuntimePolicyAndABIFence(t *testing.T) {
	ctx := t.Context()
	gate := forge_sandbox.NewDevicePolicyGate(nil, []string{forge_sandbox.BackendBwrap}, false)
	rt := sandbox_kvmqemu.NewRuntime(t.TempDir(), gate, func() sandbox_kvmqemu.HostCapabilities {
		return sandbox_kvmqemu.HostCapabilities{GOOS: "linux", KVMAvailable: true, QemuPath: "qemu-system-x86_64"}
	})
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
	}
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "denied", Spec: spec}); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied, got %v", err)
	}
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{ExpectedAbiVersion: "kvm-qemu-v999"}); !errors.Is(err, forge_sandbox.ErrAbiMismatch) {
		t.Fatalf("expected ErrAbiMismatch, got %v", err)
	}
}

// TestPlan9BridgeHandshake verifies Plan9Bridge serves a real UnixFS cursor
// over a Unix socket and answers a 9P2000.L TVERSION handshake before clean
// teardown.
func TestPlan9BridgeHandshake(t *testing.T) {
	// Build a minimal tar UnixFS cursor and serve it over Plan9Bridge.
	ctx := t.Context()
	cur := sandboxtest.TarRoot(t, map[string]string{"etc/": ""})
	sockDir, err := os.MkdirTemp("/tmp", "sw-p9-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "p9.sock")
	bridge, err := sandbox_kvmqemu.StartPlan9Bridge(ctx, sockPath, cur, nil)
	if err != nil {
		t.Fatalf("StartPlan9Bridge: %v", err)
	}
	defer bridge.Close()

	// Connect and send a 9P2000.L TVERSION frame.
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial plan9.sock: %v", err)
	}
	defer conn.Close()

	versionStr := "9P2000.L"
	msgLen := uint32(4 + 1 + 2 + 4 + 2 + len(versionStr))
	req := make([]byte, msgLen)
	binary.LittleEndian.PutUint32(req[0:4], msgLen)
	req[4] = plan9fs.TVERSION
	binary.LittleEndian.PutUint16(req[5:7], 0xFFFF)
	binary.LittleEndian.PutUint32(req[7:11], 65536)
	binary.LittleEndian.PutUint16(req[11:13], uint16(len(versionStr)))
	copy(req[13:], versionStr)
	if _, err := conn.Write(req); err != nil {
		t.Fatalf("write TVERSION: %v", err)
	}

	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		t.Fatalf("read RVERSION header: %v", err)
	}
	respSize := binary.LittleEndian.Uint32(hdr[:])
	resp := make([]byte, respSize)
	copy(resp[:4], hdr[:])
	if _, err := io.ReadFull(conn, resp[4:]); err != nil {
		t.Fatalf("read RVERSION body: %v", err)
	}
	if resp[4] != plan9fs.RVERSION {
		t.Fatalf("response type = %d, want RVERSION (%d)", resp[4], plan9fs.RVERSION)
	}
	if err := bridge.Close(); err != nil {
		t.Fatalf("Plan9Bridge.Close: %v", err)
	}
}

// TestRuntimeQMPLifecycleReconcileAndCrashLog exercises real subprocess
// spawning, QMP graceful shutdown, Worker restart Reconcile from persisted
// BackendRuntimeIdentity, SIGKILL crash-log retention, and GuestBridge Attach.
func TestRuntimeQMPLifecycleReconcileAndCrashLog(t *testing.T) {
	// Skip if python3 is unavailable to run the tiny QMP mock helper.
	ctx := t.Context()
	baseDir, err := os.MkdirTemp("/tmp", "sw-kvm-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(baseDir) })
	mockQemu := writeQMPMockScript(t, t.TempDir())
	probe := func() sandbox_kvmqemu.HostCapabilities {
		return sandbox_kvmqemu.HostCapabilities{
			GOOS:         "linux",
			KVMAvailable: true,
			QemuPath:     mockQemu,
		}
	}
	gate := forge_sandbox.NewDevicePolicyGate(nil, []string{forge_sandbox.BackendKvmQemu}, false)

	// Start a live GuestBridge server to verify Runtime.Attach over Unix socket.
	bridgeSock := filepath.Join(baseDir, "gb.sock")
	gbLn, err := (&guestbridge.Address{Kind: guestbridge.TransportUnix, SocketPath: bridgeSock}).Listen()
	if err != nil {
		t.Fatalf("listen guestbridge: %v", err)
	}
	defer gbLn.Close()
	gbCtx, cancelGB := context.WithCancel(ctx)
	gbDone := make(chan struct{})
	gbSrv := guest.NewServer([]string{"/bin/sh"}, nil)
	gbSrv.SetUIBackend(&guest.UIBackend{
		Width:  64,
		Height: 48,
		CaptureScreen: func(_ context.Context, _ string) (image.Image, error) {
			img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
			img.SetNRGBA(1, 1, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
			return img, nil
		},
	})
	go func() {
		defer close(gbDone)
		_ = gbSrv.ServeListener(gbCtx, gbLn)
	}()
	defer func() {
		cancelGB()
		_ = gbLn.Close()
		<-gbDone
	}()

	// 1. Graceful QMP Stop + GuestBridge Attach.
	hostPaths, err := sandbox_mountpolicy.NewHostPaths(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	rt1 := sandbox_kvmqemu.NewRuntimeWithConfig(sandbox_kvmqemu.Config{
		BaseDir: baseDir, Consent: gate, HostPaths: hostPaths, ProbeHost: probe,
	})
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:        forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:         []string{"/init"},
		MilliCpu:           1000,
		MemoryBytes:        256 << 20,
		StopTimeoutSeconds: 4,
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
				QemuPath:          mockQemu,
				GuestBridgeSocket: bridgeSock,
			},
		},
	}
	startRes, err := rt1.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:            "vm-qmp-graceful",
		ReservationObjectKey: "res/1",
		ExecutionObjectKey:   "exec/1",
		Generation:           1,
		Spec:                 spec,
	})
	if err != nil {
		t.Fatalf("Start(graceful): %v", err)
	}
	waitForFile(t, filepath.Join(baseDir, "vm-qmp-graceful", "qmp.sock"))

	// Attach a terminal via GuestBridge and verify live I/O.
	sess, err := rt1.Attach(ctx, "vm-qmp-graceful", &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_TERMINAL,
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	_, _ = sess.Stream.Write([]byte("echo KVM_ATTACH_OK; exit 0\n"))
	attachOut, _ := io.ReadAll(sess.Stream)
	_ = sess.Stream.Close()
	if !strings.Contains(string(attachOut), "KVM_ATTACH_OK") {
		t.Fatalf("Attach output = %q, want KVM_ATTACH_OK", string(attachOut))
	}

	// Attach virtual display over the same persistent GuestBridge connection.
	dispSess, err := rt1.Attach(ctx, "vm-qmp-graceful", &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY,
		Name: "kvm-cap-display-1",
	})
	if err != nil {
		t.Fatalf("Attach(display): %v", err)
	}
	fmtMsg, frameMsg, err := dispSess.DisplaySource.ReadFrame(ctx)
	if err != nil || fmtMsg == nil || len(frameMsg.GetData()) == 0 {
		t.Fatalf("kvm-qemu display ReadFrame failed: fmt=%v err=%v", fmtMsg, err)
	}
	inputSink := dispSess.NewDisplayInput()
	if err := inputSink.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Key{Key: &frametrack.KeyInput{Code: "KeyA", Pressed: true}},
	}); err != nil {
		t.Fatalf("kvm-qemu display input Send: %v", err)
	}
	if err := inputSink.Close(); err != nil {
		t.Fatalf("kvm-qemu display input Close: %v", err)
	}
	if err := dispSess.CloseAttachment(); err != nil {
		t.Fatalf("kvm-qemu display CloseAttachment: %v", err)
	}

	// Stop via QMP system_powerdown and confirm CleanupReceipt.
	receipt, err := rt1.Stop(ctx, "vm-qmp-graceful")
	if err != nil {
		t.Fatalf("Stop(graceful): %v", err)
	}
	if !receipt.GetRuntimeStopped() {
		t.Fatalf("expected RuntimeStopped=true, got %+v", receipt)
	}
	crashBytes, err := rt1.CrashLog("vm-qmp-graceful")
	if err != nil || !strings.Contains(string(crashBytes), "QMP_POWERDOWN_RECEIVED") {
		t.Fatalf("expected QMP powerdown marker in serial log, got %q (err=%v)", string(crashBytes), err)
	}

	// 2. Worker Restart Reconciliation against persisted BackendRuntimeIdentity.
	recRes, err := rt1.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID: "vm-reconcile-1",
		Spec:      spec,
	})
	if err != nil {
		t.Fatalf("Start(reconcile): %v", err)
	}
	waitForFile(t, filepath.Join(baseDir, "vm-reconcile-1", "qmp.sock"))

	// Construct a brand-new Runtime instance (empty in-memory map) simulating
	// a Worker daemon restart, reconcile, and stop the adopted process.
	rtRestarted := sandbox_kvmqemu.NewRuntime(baseDir, gate, probe)
	reconciled, err := rtRestarted.Reconcile(ctx, recRes.Identity)
	if err != nil {
		t.Fatalf("Reconcile(running): %v", err)
	}
	if !reconciled.Running {
		t.Fatal("expected Reconcile to discover surviving QEMU process")
	}
	stopReceipt, err := rtRestarted.Stop(ctx, "vm-reconcile-1")
	if err != nil || !stopReceipt.GetRuntimeStopped() {
		t.Fatalf("Stop(adopted) failed: receipt=%+v err=%v", stopReceipt, err)
	}
	afterStop, err := rtRestarted.Reconcile(ctx, recRes.Identity)
	if err != nil || afterStop.Running || !afterStop.Cleanup.GetRuntimeStopped() {
		t.Fatalf("Reconcile(after stop) = %+v, err=%v", afterStop, err)
	}

	// 3. Force-Kill (SIGKILL) Crash Log Retention & Capacity Release.
	killRes, err := rt1.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID: "vm-sigkill-crash",
		Spec:      spec,
	})
	if err != nil {
		t.Fatalf("Start(sigkill): %v", err)
	}
	serialPath := filepath.Join(baseDir, "vm-sigkill-crash", "serial.log")
	waitForFile(t, serialPath)
	pidBytes, err := os.ReadFile(filepath.Join(baseDir, "vm-sigkill-crash", "qemu.pid"))
	if err != nil {
		t.Fatalf("read qemu.pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil {
		t.Fatalf("parse pid: %v", err)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	_, _, _ = killRes.Wait(ctx)
	killReceipt, err := rt1.Stop(ctx, "vm-sigkill-crash")
	if err != nil || !killReceipt.GetRuntimeStopped() {
		t.Fatalf("Stop(after SIGKILL) failed: receipt=%+v err=%v", killReceipt, err)
	}
	retained, err := rt1.CrashLog("vm-sigkill-crash")
	if err != nil || !strings.Contains(string(retained), "MOCK_QEMU_BOOTED") {
		t.Fatalf("expected retained crash log after SIGKILL, got %q (err=%v)", string(retained), err)
	}
	if slices.Contains(startRes.Identity.GetStopEnv(), "") {
		t.Fatal("unexpected empty StopEnv entry")
	}
}

// TestHelperQMPMock is invoked as a subprocess by writeQMPMockScript when
// SPACEWAVE_MOCK_QEMU=1. It implements QEMU's -qmp, -pidfile, and -serial
// flags in pure Go with zero external interpreter dependencies.
func TestHelperQMPMock(t *testing.T) {
	// Return immediately during normal go test runs.
	if os.Getenv("SPACEWAVE_MOCK_QEMU") != "1" {
		return
	}

	// Parse QEMU -qmp, -pidfile, and -serial flags from os.Args after "--".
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

	// Write pidfile and boot marker to serial.log.
	if pidPath != "" {
		_ = os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	appendSerial := func(line string) {
		if serialPath == "" {
			return
		}
		f, err := os.OpenFile(serialPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}
	appendSerial("MOCK_QEMU_BOOTED")

	// Ignore SIGTERM, and every QMP request to stop, when asked to be stubborn.
	stubborn := os.Getenv("SPACEWAVE_MOCK_QEMU_STUBBORN") == "1"
	if stubborn {
		signal.Ignore(syscall.SIGTERM)
	}

	// Listen on qmp.sock and answer QMP commands until system_powerdown or quit.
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
			case "query-status":
				_, _ = conn.Write([]byte(`{"return":{"running":true,"status":"running"}}` + "\n"))
			case "system_powerdown", "quit":
				if stubborn {
					_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
					continue
				}
				appendSerial("QMP_POWERDOWN_RECEIVED")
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

// writeQMPMockScript writes a minimal POSIX sh launcher invoking the current
// Go test binary's TestHelperQMPMock subprocess.
func writeQMPMockScript(t *testing.T, dir string) string {
	// Resolve the running test binary and emit an executable wrapper script.
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	scriptPath := filepath.Join(dir, "mock-qemu")
	script := "#!/bin/sh\nexport SPACEWAVE_MOCK_QEMU=1\nexec " + strconv.Quote(exe) + " -test.run=^TestHelperQMPMock$ -- \"$@\"\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock-qemu: %v", err)
	}
	return scriptPath
}

// waitForFile waits briefly for a subprocess-created socket or log file.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}
