// Package os_container runs isolated Linux containers over s4fs-mounted
// UnixFS or direct OCI HTTP RANGE trees without requiring a Docker daemon.
package os_container

import (
	"errors"
	"strings"

	"github.com/s4wave/spacewave/os/container/egress"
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
	// ScratchDir is an existing host directory on a disk for the changes to
	// CopyOnWrite mounts. The caller deletes it after the container exits.
	ScratchDir string
	// Privileged enables full device/capability access when required.
	Privileged bool
	// ReadOnlyRoot mounts the root filesystem read-only instead of attaching a
	// writable copy-on-write OverlayFSCursor.
	ReadOnlyRoot bool
	// ShareHostNetwork disables CLONE_NEWNET when true. The default (false)
	// isolates the container in an empty network namespace (NET_NONE).
	ShareHostNetwork bool
	// EgressAllowlist lists the public HTTPS hosts the container may reach, as
	// "host" or "host:port". Its processes find a proxy to them in HTTPS_PROXY
	// and have no other network. Empty allows none.
	EgressAllowlist []string
	// MilliCPU limits the container to this many thousandths of a core. Zero sets
	// no CPU limit.
	MilliCPU uint64
	// MemoryBytes limits the memory the container's processes, page cache and
	// tmpfs files use together, without swap. Zero sets no memory limit.
	MemoryBytes uint64
	// CgroupPath is a trusted cgroup v2 directory the container's own cgroup is
	// created in. Empty selects a directory shared by every limited container.
	// A container without limits enters CgroupPath itself.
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

	// Require an allowlist to name hosts and to be the container's only network.
	if len(s.EgressAllowlist) != 0 {
		if s.ShareHostNetwork {
			return errors.New("container: an egress allowlist needs the container's own network")
		}
		if _, err := egress.ParseAllowlist(s.EgressAllowlist); err != nil {
			return err
		}
	}

	// Validate each mount target is an absolute path inside the container.
	for _, m := range s.Mounts {
		if !strings.HasPrefix(m.Target, "/") {
			return errors.New("container: mount target must be absolute: " + m.Target)
		}
		if m.CopyOnWrite {
			if m.ReadOnly {
				return errors.New("container: a copy-on-write mount cannot be read-only: " + m.Target)
			}
			if m.Cursor == nil && (m.Source == "" || s.ScratchDir == "") {
				return errors.New("container: a copy-on-write mount needs a source and a scratch directory and cannot be read-only: " + m.Target)
			}
		}
	}
	return nil
}
