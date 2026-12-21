package os_qemu

import "io"

// BootMode selects the guest kernel command line profile.
type BootMode string

const (
	// BootModeSkiffOS boots a standard SkiffOS/Buildroot initramfs image.
	BootModeSkiffOS BootMode = "skiffos"
	// BootModeSpacewave boots a Spacewave OS spacewave-init image with /store.
	BootModeSpacewave BootMode = "spacewave"
	// defaultQemuBinary is the default x86_64 QEMU executable name.
	defaultQemuBinary = "qemu-system-x86_64"
	// defaultSessionMemoryMiB is the default guest memory size in MiB.
	defaultSessionMemoryMiB = 1536
	// defaultSessionVCPUs is the default guest vCPU count.
	defaultSessionVCPUs = 2
	// defaultDiskSizeMiB is the default disposable virtual disk size in MiB.
	defaultDiskSizeMiB = 4096
)

// SessionConfig configures an interactive QEMU guest with a persistent serial
// console socket, serial log, QMP socket, and disposable virtual disk.
type SessionConfig struct {
	// RuntimeDir holds console.sock, qmp.sock, serial.log, and qemu.pid.
	RuntimeDir string
	// QemuPath overrides the QEMU executable path.
	QemuPath string
	// KernelPath is the verified bzImage path.
	KernelPath string
	// InitramfsPath is the verified initramfs archive path (rootfs.cpio.lz4).
	InitramfsPath string
	// DiskPath is the disposable raw virtio disk image path.
	DiskPath string
	// DiskSizeMiB sets the size in MiB when creating a missing disposable disk.
	DiskSizeMiB uint64
	// ConfigDiskPath is an optional secondary config disk image path.
	ConfigDiskPath string
	// Accel selects "auto", "kvm", or "tcg"; defaults to "auto".
	Accel string
	// MemoryMiB sets guest RAM in MiB; defaults to 1536.
	MemoryMiB uint64
	// VCPUs sets guest vCPU count; defaults to 2.
	VCPUs uint64
	// BootMode selects "skiffos" or "spacewave"; defaults to "skiffos".
	BootMode BootMode
	// EnableUserNet attaches a QEMU user-mode SLIRP NIC and ip=dhcp.
	EnableUserNet bool
	// Detach starts QEMU in its own session so caller terminal exit does not SIGHUP it.
	Detach bool
	// ExtraKernelArgs appends additional kernel command line parameters.
	ExtraKernelArgs string
	// Stderr receives QEMU process stderr output.
	Stderr io.Writer
}
