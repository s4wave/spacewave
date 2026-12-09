// Package os_container runs isolated Linux containers over s4fs-mounted
// UnixFS or direct OCI HTTP RANGE trees without requiring a Docker daemon.
package os_container

import (
	"errors"
	"strings"
)

// ContainerSpec describes one s4fs-mounted container workload placed on a
// Spacewave OS Machine.
type ContainerSpec struct {
	// Name uniquely identifies the container within the Machine.
	Name string
	// Image identifies the container root: a Space UnixFS object key or an
	// OCI/Docker image reference mounted via db/unixfs/oci.
	Image string
	// Entrypoint overrides the image entrypoint when non-empty.
	Entrypoint []string
	// Args holds command arguments passed to the entrypoint.
	Args []string
	// Env holds KEY=VALUE environment variables.
	Env []string
	// WorkDir is the initial working directory inside the container.
	WorkDir string
	// Mounts lists runtime storage and bind mounts attached to the container.
	Mounts []MountSpec
	// Privileged enables full device/capability access when required.
	Privileged bool
	// ReadOnlyRoot mounts the root filesystem read-only instead of attaching a
	// writable copy-on-write OverlayFSCursor.
	ReadOnlyRoot bool
	// ShareHostNetwork disables CLONE_NEWNET when true. The default (false)
	// isolates the container in an empty network namespace (NET_NONE).
	ShareHostNetwork bool
	// UnshareUser enables a private Linux user namespace mapping root to the
	// caller's UID and GID.
	UnshareUser bool
	// CgroupPath optionally places the container inside a Linux cgroup v2
	// directory with CLONE_NEWCGROUP.
	CgroupPath string
}

// Validate checks that ContainerSpec carries a valid name, image, workdir, and
// mounts.
func (s *ContainerSpec) Validate() error {
	// Require non-empty container name and image reference.
	if s == nil {
		return errors.New("container: spec cannot be nil")
	}
	if strings.TrimSpace(s.Name) == "" {
		return errors.New("container: name is required")
	}
	if strings.TrimSpace(s.Image) == "" {
		return errors.New("container: image is required")
	}

	// Require an absolute working directory when specified.
	if s.WorkDir != "" && !strings.HasPrefix(s.WorkDir, "/") {
		return errors.New("container: workdir must be absolute: " + s.WorkDir)
	}

	// Validate each mount target is an absolute path inside the container.
	for _, m := range s.Mounts {
		if !strings.HasPrefix(m.Target, "/") {
			return errors.New("container: mount target must be absolute: " + m.Target)
		}
	}
	return nil
}
