package v86_wazero

import unixfs_v86fs "github.com/s4wave/spacewave/db/unixfs/v86fs"

const (
	// DefaultV86FSRootCmdline is the kernel command line for a v86fs guest
	// root. The guest must boot through /sbin/init so busybox inittab gives
	// ttyS0 a controlling terminal with job control. Bash as PID 1 breaks
	// Ctrl-C/SIGINT.
	DefaultV86FSRootCmdline = "rw init=/sbin/init root=v86fs rootfstype=v86fs rootflags= console=ttyS0"
	// DefaultHost9PRootCmdline is the kernel command line for a host 9p guest
	// root, booting the same way through /sbin/init as DefaultV86FSRootCmdline.
	DefaultHost9PRootCmdline = "rw init=/sbin/init root=host9p rootfstype=9p rootflags=trans=virtio,cache=loose console=ttyS0"
)

// HostBootOptions configures the minimal CPU bootstrap before the run loop.
type HostBootOptions struct {
	// EnableJIT selects the wasm JIT instead of the interpreter.
	EnableJIT bool
	// MemorySize is the guest RAM size in bytes.
	MemorySize uint32
	// MinimumMemorySize is the smallest RAM size the boot may use.
	MinimumMemorySize uint32
	// BIOS is the 16-bit BIOS image.
	BIOS []byte
	// VGABIOS is the VGA BIOS image.
	VGABIOS []byte
	// Kernel is the Linux kernel image.
	Kernel []byte
	// Initrd is the initramfs image.
	Initrd []byte
	// Cmdline overrides the default kernel command line when set.
	Cmdline string
	// Host9PFS serves the 9p host filesystem the guest root may name.
	Host9PFS *Host9PFS
	// V86FSServer serves the v86fs guest root.
	V86FSServer *unixfs_v86fs.Server
	// Networking configures the guest user-mode network.
	Networking *NetworkConfig
}

// kernelCmdline returns the configured cmdline or the default for the selected
// root filesystem.
func (o HostBootOptions) kernelCmdline() string {
	if o.Cmdline != "" {
		return o.Cmdline
	}
	if o.V86FSServer != nil {
		return DefaultV86FSRootCmdline
	}
	return DefaultHost9PRootCmdline
}
