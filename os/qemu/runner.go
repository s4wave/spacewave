// Package os_qemu folds standalone Spacewave OS QEMU console/boot invocations
// onto forge/sandbox/kvmqemu so Spacewave has a single QEMU argv, QMP
// lifecycle, and crash-log owner.
package os_qemu

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_kvmqemu "github.com/s4wave/spacewave/forge/sandbox/kvmqemu"
)

// ConsoleOptions configures a Spacewave OS QEMU boot routed through
// forge/sandbox/kvmqemu.
type ConsoleOptions struct {
	// RuntimeID identifies this VM instance; defaults to "os-qemu-console".
	RuntimeID string
	// QemuPath overrides the QEMU executable path.
	QemuPath string
	// KernelPath is the Spacewave OS bzImage path.
	KernelPath string
	// InitramfsPath is the Spacewave OS initramfs archive path.
	InitramfsPath string
	// DiskPath is the writable Spacewave OS virtio disk image path.
	DiskPath string
	// ConfigDiskPath is an optional secondary configuration disk image path.
	ConfigDiskPath string
	// Accel selects "kvm", "tcg", or "auto"; defaults to "kvm".
	Accel string
	// NetworkMode selects guest networking; defaults to NETWORK_MODE_NONE.
	NetworkMode forge_sandbox.NetworkMode
	// GuestBridgeSocket overrides the GuestBridge transport with a Unix socket path.
	GuestBridgeSocket string
	// MemoryBytes sets guest memory; defaults to 768 MiB.
	MemoryBytes uint64
	// MilliCPU sets guest CPU; defaults to 1000 (1 vCPU).
	MilliCPU uint64
	// ExtraKernelArgs appends additional kernel cmdline arguments.
	ExtraKernelArgs string
	// BaseDir overrides the per-instance runtime directory parent.
	BaseDir string
	// Stdout receives streaming QEMU output.
	Stdout io.Writer
	// Stderr receives streaming QEMU error output.
	Stderr io.Writer
}

// ResolveAccel resolves "auto" to "kvm" when /dev/kvm is read-write accessible
// and falls back to "tcg" otherwise. Explicit "kvm" or "tcg" values pass through.
func ResolveAccel(requested string) string {
	// Normalize empty and explicit accelerator choices before probing /dev/kvm.
	clean := strings.ToLower(strings.TrimSpace(requested))
	if clean == "" {
		return "kvm"
	}
	if clean != "auto" {
		return clean
	}

	// Probe /dev/kvm read-write access and fall back to tcg when unavailable.
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return "tcg"
	}
	_ = f.Close()
	return "kvm"
}

// HasVhostVsock reports whether /dev/vhost-vsock is read-write accessible.
func HasVhostVsock() bool {
	f, err := os.OpenFile("/dev/vhost-vsock", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// BuildStartRequest converts ConsoleOptions into a unified SandboxSpec and
// StartRequest targeting forge/sandbox/kvmqemu.
func BuildStartRequest(opts *ConsoleOptions) (*forge_sandbox.StartRequest, error) {
	// Validate required boot inputs before applying defaults.
	if opts == nil {
		return nil, errors.New("os/qemu: options are required")
	}
	if strings.TrimSpace(opts.KernelPath) == "" {
		return nil, errors.New("os/qemu: kernel path is required")
	}

	// Apply defaults for runtime ID and guest capacity.
	runtimeID := strings.TrimSpace(opts.RuntimeID)
	if runtimeID == "" {
		runtimeID = "os-qemu-console"
	}
	mem := opts.MemoryBytes
	if mem == 0 {
		mem = 768 << 20
	}
	cpu := opts.MilliCPU
	if cpu == 0 {
		cpu = 1000
	}

	// Resolve accelerator, network mode, and optional Unix GuestBridge socket.
	accel := ResolveAccel(opts.Accel)
	netMode := opts.NetworkMode
	if netMode == forge_sandbox.NetworkMode_NETWORK_MODE_UNKNOWN {
		netMode = forge_sandbox.NetworkMode_NETWORK_MODE_NONE
	}
	bridgeSock := strings.TrimSpace(opts.GuestBridgeSocket)

	// Build a SandboxSpec pinned to kvm-qemu with the requested network mode.
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    netMode,
		Entrypoint:     []string{"/init"},
		MilliCpu:       cpu,
		MemoryBytes:    mem,
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
				QemuPath:          opts.QemuPath,
				KernelPath:        opts.KernelPath,
				InitramfsPath:     opts.InitramfsPath,
				DiskPath:          opts.DiskPath,
				ConfigDiskPath:    opts.ConfigDiskPath,
				Accel:             accel,
				ExtraKernelArgs:   opts.ExtraKernelArgs,
				GuestBridgeSocket: bridgeSock,
			},
		},
	}
	return &forge_sandbox.StartRequest{
		RuntimeID: runtimeID,
		Spec:      spec,
		Stdout:    opts.Stdout,
		Stderr:    opts.Stderr,
	}, nil
}

// RunConsole boots a Spacewave OS guest through forge/sandbox/kvmqemu, waits
// for exit or cancellation, and guarantees QMP/SIGTERM/SIGKILL teardown via
// Runtime.Stop before returning.
func RunConsole(ctx context.Context, opts *ConsoleOptions) (int, error) {
	// Fall back to a Unix GuestBridge socket when /dev/vhost-vsock is unavailable.
	effective := *opts
	if strings.TrimSpace(effective.GuestBridgeSocket) == "" && !HasVhostVsock() {
		base := strings.TrimSpace(effective.BaseDir)
		if base == "" {
			base = os.TempDir()
		}
		rtID := strings.TrimSpace(effective.RuntimeID)
		if rtID == "" {
			rtID = "os-qemu-console"
		}
		effective.GuestBridgeSocket = filepath.Join(base, rtID, "guestbridge.sock")
	}

	// Construct the unified StartRequest and kvm-qemu runtime.
	req, err := BuildStartRequest(&effective)
	if err != nil {
		return -1, err
	}
	if req.Stdout == nil {
		req.Stdout = os.Stdout
	}
	if req.Stderr == nil {
		req.Stderr = os.Stderr
	}
	rt := sandbox_kvmqemu.NewRuntime(effective.BaseDir, nil, nil)

	// Start the VM and ensure fenced Stop runs on return.
	res, err := rt.Start(ctx, req)
	if err != nil {
		return -1, err
	}
	defer func() {
		_, _ = rt.Stop(context.WithoutCancel(ctx), req.RuntimeID)
	}()
	exitCode, _, waitErr := res.Wait(ctx)
	return exitCode, waitErr
}
