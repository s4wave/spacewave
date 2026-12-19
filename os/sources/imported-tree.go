package os_sources

import "github.com/s4wave/spacewave/db/block"

// ImportedTree summarizes a staged tar archive imported into a content-addressed
// Space UnixFS tree with symlinks, modes, digests, ELF checks, and kernel metadata.
type ImportedTree struct {
	// RootRef is the content-addressed UnixFS root BlockRef stored in WorldState.
	RootRef *block.BlockRef
	// ManifestDigest is the deterministic SHA-256 hex digest over sorted entries.
	ManifestDigest string
	// TotalBytes is the sum of all regular file sizes.
	TotalBytes int64
	// FileCount is the count of regular files and symlinks.
	FileCount int
	// DetectedArch is the verified ELF architecture found in the archive.
	DetectedArch Arch
	// DetectedABI is the verified userspace ABI found in the archive.
	DetectedABI UserspaceABI
	// KernelRelease is the kernel release discovered from /boot or /lib/modules.
	KernelRelease string
	// KernelConfig holds parsed CONFIG_* assignments from /boot/config-* or .config.
	KernelConfig map[string]string
	// DetectedDrivers lists sorted normalized kernel module names (.ko*).
	DetectedDrivers []string
	// DetectedFirmware lists sorted firmware paths under lib/firmware or firmware/.
	DetectedFirmware []string
	// Services lists init services detected under systemd, openrc, or init.d paths.
	Services []ServiceUnit
	// FileOwners lists sorted FileOwnership entries for every staged path.
	FileOwners []FileOwnership
}
