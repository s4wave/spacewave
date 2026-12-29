package os_container

import (
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/os/boot"
)

// MountSpec describes one bind or runtime storage mount inside a container.
type MountSpec struct {
	// Source is the host path or Space/UnixFS object key.
	Source string
	// Target is the absolute mountpoint inside the container namespace.
	Target string
	// Mode selects whether runtime storage is a Space/UnixFS Volume or direct
	// local ext4/xfs directory.
	Mode boot.DataMountMode
	// ReadOnly mounts the target read-only when true. Later mounts can still go
	// below the target of a Cursor, which does not change.
	ReadOnly bool
	// NoSuidNoDev makes the kernel ignore set-user-ID bits and device files in a
	// bind mount. Set it when the workload can write to Source.
	NoSuidNoDev bool
	// CopyOnWrite keeps the container's changes out of Source or Cursor and
	// discards them on exit. Host-directory mounts write into the container's
	// ScratchDir; Cursor mounts write into an ephemeral in-memory overlay.
	// ReadOnly must be unset.
	CopyOnWrite bool
	// Tmpfs mounts an empty tmpfs at Target, when set, instead of Source. Its files
	// count against the container's memory limit and vanish when it exits.
	Tmpfs bool
	// Cursor is the UnixFS cursor served, when set, over its own /dev/s4fs channel at
	// Target instead of bind-mounting Source. The caller owns and releases it after
	// the container exits.
	Cursor unixfs.FSCursor
}
