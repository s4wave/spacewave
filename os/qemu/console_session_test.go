package os_qemu_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_qemu "github.com/s4wave/spacewave/os/qemu"
)

// TestResolveAccelAndBuildStartRequestOptions verifies auto/explicit accel,
// user networking, and Unix GuestBridgeSocket wiring on BuildStartRequest.
func TestResolveAccelAndBuildStartRequestOptions(t *testing.T) {
	// Verify explicit accelerator values pass through unchanged.
	if got := os_qemu.ResolveAccel("tcg"); got != "tcg" {
		t.Fatalf("ResolveAccel(tcg) = %q, want tcg", got)
	}
	if got := os_qemu.ResolveAccel("kvm"); got != "kvm" {
		t.Fatalf("ResolveAccel(kvm) = %q, want kvm", got)
	}
	auto := os_qemu.ResolveAccel("auto")
	if auto != "kvm" && auto != "tcg" {
		t.Fatalf("ResolveAccel(auto) = %q, want kvm or tcg", auto)
	}

	// Verify NetworkMode and GuestBridgeSocket propagate into the SandboxSpec.
	req, err := os_qemu.BuildStartRequest(&os_qemu.ConsoleOptions{
		KernelPath:        "/boot/bzImage",
		InitramfsPath:     "/boot/rootfs.cpio.lz4",
		DiskPath:          "/tmp/disk.img",
		Accel:             "tcg",
		NetworkMode:       forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET,
		GuestBridgeSocket: "/tmp/guestbridge.sock",
	})
	if err != nil {
		t.Fatalf("BuildStartRequest: %v", err)
	}
	if req.Spec.EffectiveNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET {
		t.Fatalf("NetworkMode = %s, want NETWORK_MODE_INTERNET", req.Spec.EffectiveNetworkMode().String())
	}
	if got := req.Spec.GetKvmQemu().GetGuestBridgeSocket(); got != "/tmp/guestbridge.sock" {
		t.Fatalf("GuestBridgeSocket = %q, want /tmp/guestbridge.sock", got)
	}
}

// TestBuildSessionArgsModes verifies QEMU argv generation for both plain
// SkiffOS and Spacewave OS boot modes, user networking, and serial console socket.
func TestBuildSessionArgsModes(t *testing.T) {
	// Verify plain SkiffOS mode with user networking and serial chardev socket.
	tmp := t.TempDir()
	_, args, info, err := os_qemu.BuildSessionArgs(&os_qemu.SessionConfig{
		RuntimeDir:    tmp,
		KernelPath:    "/tmp/bzImage",
		InitramfsPath: "/tmp/rootfs.cpio.lz4",
		DiskPath:      filepath.Join(tmp, "disk.img"),
		Accel:         "tcg",
		BootMode:      os_qemu.BootModeSkiffOS,
		EnableUserNet: true,
	})
	if err != nil {
		t.Fatalf("BuildSessionArgs(skiffos): %v", err)
	}
	if info.ConsoleSocket != filepath.Join(tmp, "console.sock") {
		t.Fatalf("ConsoleSocket = %q", info.ConsoleSocket)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-machine accel=tcg",
		"-cpu max",
		"root=/dev/ram0",
		"ip=dhcp",
		"-netdev user,id=net0",
		"console.sock,server=on,wait=off,logfile=",
		"-serial chardev:ser0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("skiffos args missing %q in %s", want, joined)
		}
	}

	// Verify Spacewave OS mode includes spacewave-init console parameters and -nic none.
	_, swArgs, _, err := os_qemu.BuildSessionArgs(&os_qemu.SessionConfig{
		RuntimeDir:    tmp,
		KernelPath:    "/tmp/bzImage",
		InitramfsPath: "/tmp/initramfs.cpio.lz4",
		DiskPath:      filepath.Join(tmp, "disk.img"),
		Accel:         "tcg",
		BootMode:      os_qemu.BootModeSpacewave,
		EnableUserNet: false,
	})
	if err != nil {
		t.Fatalf("BuildSessionArgs(spacewave): %v", err)
	}
	swJoined := strings.Join(swArgs, " ")
	if !strings.Contains(swJoined, "SPACEWAVE_OS_MODE=console") {
		t.Fatalf("spacewave args missing SPACEWAVE_OS_MODE=console: %s", swJoined)
	}
	if !slices.Contains(swArgs, "-nic") {
		t.Fatalf("expected -nic none when EnableUserNet=false: %v", swArgs)
	}
}

// TestEnsureDisposableDiskSafety verifies physical /dev/* rejection and sparse
// disposable disk creation.
func TestEnsureDisposableDiskSafety(t *testing.T) {
	// Refuse physical block device paths.
	if err := os_qemu.EnsureDisposableDisk("/dev/sda", 64); err == nil {
		t.Fatal("expected EnsureDisposableDisk to refuse /dev/sda")
	}

	// Refuse a link to a device outside /dev, and a size no file can have.
	link := filepath.Join(t.TempDir(), "disk.img")
	if err := os.Symlink(os.DevNull, link); err != nil {
		t.Fatal(err)
	}
	if err := os_qemu.EnsureDisposableDisk(link, 64); err == nil {
		t.Error("expected EnsureDisposableDisk to refuse a link to a device")
	}
	if err := os_qemu.EnsureDisposableDisk(filepath.Join(t.TempDir(), "disk.img"), 1<<44+1); err == nil {
		t.Error("expected EnsureDisposableDisk to refuse an overflowing size")
	}

	// Create a new sparse disposable disk and preserve it on repeat calls.
	disk := filepath.Join(t.TempDir(), "nested", "disk.img")
	if err := os_qemu.EnsureDisposableDisk(disk, 16); err != nil {
		t.Fatalf("EnsureDisposableDisk: %v", err)
	}
	st, err := os.Stat(disk)
	if err != nil {
		t.Fatalf("Stat disk: %v", err)
	}
	if st.Size() != 16<<20 {
		t.Fatalf("disk size = %d, want %d", st.Size(), 16<<20)
	}
	if err := os_qemu.EnsureDisposableDisk(disk, 32); err != nil {
		t.Fatalf("EnsureDisposableDisk existing: %v", err)
	}
}

// TestAttachSerialSocket verifies bidirectional serial console bridging over a
// Unix domain socket.
func TestAttachSerialSocket(t *testing.T) {
	// Create a mock QEMU serial Unix socket server that echoes one line.
	sock := filepath.Join(t.TempDir(), "console.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 64)
		n, _ := conn.Read(buf)
		_, _ = conn.Write([]byte("echo:" + string(buf[:n])))
	}()

	// Attach and confirm stdin reaches the socket and stdout receives the reply.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := os_qemu.AttachSerialSocket(ctx, sock, strings.NewReader("hello\n"), &out); err != nil {
		t.Fatalf("AttachSerialSocket: %v", err)
	}
	if out.String() != "echo:hello\n" {
		t.Fatalf("AttachSerialSocket output = %q, want %q", out.String(), "echo:hello\n")
	}
}
