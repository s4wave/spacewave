package os_container

import "github.com/s4wave/spacewave/os/boot"

// MountSpec describes one bind or runtime storage mount inside a container.
type MountSpec struct {
	// Source is the host path or Space/UnixFS object key.
	Source string
	// Target is the absolute mountpoint inside the container namespace.
	Target string
	// Mode selects whether runtime storage is a Space/UnixFS Volume or direct
	// local ext4/xfs directory.
	Mode boot.DataMountMode
	// ReadOnly mounts the target read-only when true.
	ReadOnly bool
}
