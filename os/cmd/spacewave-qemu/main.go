// Command spacewave-qemu launches a Spacewave OS guest through the unified
// forge/sandbox/kvmqemu SandboxRuntime adapter, retiring parallel QEMU launch
// scripts.
package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"strings"
	"syscall"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_qemu "github.com/s4wave/spacewave/os/qemu"
)

func main() {
	// Bind QEMU image and runtime flags.
	var (
		opts    os_qemu.ConsoleOptions
		memMB   uint64
		netMode string
	)
	flag.StringVar(&opts.RuntimeID, "runtime-id", "os-qemu-console", "sandbox runtime identifier")
	flag.StringVar(&opts.QemuPath, "qemu", "", "QEMU executable path override")
	flag.StringVar(&opts.KernelPath, "kernel", "", "path to bzImage kernel")
	flag.StringVar(&opts.InitramfsPath, "initramfs", "", "path to initramfs archive")
	flag.StringVar(&opts.DiskPath, "disk", "", "path to raw virtio disk image")
	flag.StringVar(&opts.ConfigDiskPath, "config-disk", "", "path to optional secondary config disk image")
	flag.StringVar(&opts.GuestBridgeSocket, "guestbridge-socket", "", "optional Unix socket path for GuestBridge")

	// Bind accelerator, network, resource, and runtime directory flags and parse them.
	flag.StringVar(&opts.Accel, "accel", "auto", "QEMU accelerator (auto, kvm, or tcg)")
	flag.StringVar(&netMode, "network", "none", "guest networking mode (none or user)")
	flag.Uint64Var(&memMB, "memory-mb", 768, "guest memory in MiB")
	flag.StringVar(&opts.ExtraKernelArgs, "extra-kernel-args", "", "extra kernel command line arguments")
	flag.StringVar(&opts.BaseDir, "runtime-dir", "", "parent directory for QMP socket, pidfile, and serial log")
	flag.Parse()
	opts.MemoryBytes = memMB << 20
	if strings.EqualFold(strings.TrimSpace(netMode), "user") {
		opts.NetworkMode = forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET
	}

	// Run the guest through forge/sandbox/kvmqemu until exit or signal.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	exitCode, err := os_qemu.RunConsole(ctx, &opts)
	if err != nil {
		_, _ = os.Stderr.WriteString("spacewave-qemu: " + err.Error() + "\n")
		if exitCode == 0 {
			exitCode = 1
		}
	}
	if exitCode < 0 {
		exitCode = 1
	}
	os.Exit(exitCode)
}
