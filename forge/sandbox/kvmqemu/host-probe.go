// Package sandbox_kvmqemu implements the Linux QEMU + KVM SandboxRuntime
// adapter booting Spacewave OS (os/skiff + os/boot + s4fs-kmod) as the primary
// managed guest image, with db/unixfs/plan9fs (virtio-9p) fallback for stock
// Linux kernels, QMP lifecycle management, and zero-SSH GuestBridge attachment.
package sandbox_kvmqemu

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

const (
	// defaultKVMDevicePath is the Linux KVM character device path.
	defaultKVMDevicePath = "/dev/kvm"
	// defaultQemuBinary is the default x86_64 QEMU system emulator binary.
	defaultQemuBinary = "qemu-system-x86_64"
	// desktopHostLockEnv optionally marks an active interactive desktop host
	// lock (e.g. "1", "true", or a path to an existing lock file) that blocks
	// automated KVM sandbox admission on desktop hosts such as thumper.
	desktopHostLockEnv = "SPACEWAVE_DESKTOP_HOST_LOCK"
)

// HostCapabilities summarizes the Linux KVM, QEMU, nested virtualization, and
// desktop host lock state observed on the current host.
type HostCapabilities struct {
	// GOOS is the host operating system name.
	GOOS string
	// KVMAvailable reports whether /dev/kvm is openable read/write by this process.
	KVMAvailable bool
	// KVMPath is the checked KVM device path.
	KVMPath string
	// QemuPath is the resolved QEMU executable path, empty when not installed.
	QemuPath string
	// NestedKVM reports whether the host kernel advertises nested KVM support.
	NestedKVM bool
	// DesktopLocked reports whether an active desktop host lock currently
	// blocks automated KVM sandbox admission on this host.
	DesktopLocked bool
	// DesktopLockReason describes why DesktopLocked is true.
	DesktopLockReason string
}

// HostProbeFunc probes HostCapabilities on the current machine.
type HostProbeFunc func() HostCapabilities

// DesktopLockFunc reports whether an active desktop host lock blocks KVM
// admission and returns an operator-visible reason when locked.
type DesktopLockFunc func() (bool, string)

// DetectHostCapabilities probes the local host for Linux /dev/kvm read/write
// access, qemu-system-x86_64 availability, nested KVM support, and any active
// desktop host lock.
func DetectHostCapabilities() HostCapabilities {
	return DetectHostCapabilitiesWithLock(DefaultDesktopHostLock)
}

// DetectHostCapabilitiesWithLock probes local host capabilities using lockCheck
// to evaluate whether an active desktop host lock blocks admission.
func DetectHostCapabilitiesWithLock(lockCheck DesktopLockFunc) HostCapabilities {
	// Probe QEMU binary and host OS baseline.
	qemuPath, _ := exec.LookPath(defaultQemuBinary)
	caps := HostCapabilities{
		GOOS:     runtime.GOOS,
		KVMPath:  defaultKVMDevicePath,
		QemuPath: qemuPath,
	}

	// Check /dev/kvm read/write accessibility and nested KVM parameters on Linux.
	if runtime.GOOS == "linux" {
		if f, err := os.OpenFile(defaultKVMDevicePath, os.O_RDWR, 0); err == nil {
			_ = f.Close()
			caps.KVMAvailable = true
		}
		caps.NestedKVM = detectNestedKVM()
	}

	// Evaluate active desktop host lock state.
	if lockCheck != nil {
		caps.DesktopLocked, caps.DesktopLockReason = lockCheck()
	}
	return caps
}

// DefaultDesktopHostLock checks SPACEWAVE_DESKTOP_HOST_LOCK for an active
// interactive desktop host lock. A value of "1" or "true" enables the lock
// directly; any other non-empty value is treated as a lock file path that
// activates the lock while present on disk.
func DefaultDesktopHostLock() (bool, string) {
	// Read the environment variable and return unlocked when unset or false.
	val := strings.TrimSpace(os.Getenv(desktopHostLockEnv))
	if val == "" || val == "0" || strings.EqualFold(val, "false") {
		return false, ""
	}
	if val == "1" || strings.EqualFold(val, "true") {
		return true, "active desktop host lock (" + desktopHostLockEnv + ")"
	}
	if _, err := os.Stat(val); err == nil { //nolint:gosec // operator-configured lock file path from SPACEWAVE_DESKTOP_HOST_LOCK
		return true, "active desktop host lock file present: " + val
	}
	return false, ""
}

// detectNestedKVM checks Intel and AMD KVM sysfs parameters for nested support.
func detectNestedKVM() bool {
	for _, p := range []string{
		"/sys/module/kvm_intel/parameters/nested",
		"/sys/module/kvm_amd/parameters/nested",
	} {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		val := strings.TrimSpace(string(data))
		if val == "Y" || val == "1" || strings.EqualFold(val, "true") {
			return true
		}
	}
	return false
}
