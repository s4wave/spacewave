//go:build linux

package sandbox_s4fsns

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_container "github.com/s4wave/spacewave/os/container"
	"golang.org/x/sys/unix"
)

// s4fsDevicePath is the s4fs kernel module's control device.
const s4fsDevicePath = "/dev/s4fs"

// runNamespace executes the container inside isolated Linux namespaces over
// /dev/s4fs using os/container.
func runNamespace(
	ctx context.Context,
	spec *os_container.ContainerSpec,
	rootCursor unixfs.FSCursor,
	upperCursor unixfs.FSCursor,
	mountDir string,
) (*os_container.ExecResult, error) {
	return os_container.RunInNamespaceWithOptions(ctx, spec, rootCursor, upperCursor, mountDir)
}

// checkHost reports ErrBackendUnavailable unless this process can open
// /dev/s4fs read-write, holds CAP_SYS_ADMIN, which unsharing the mount
// namespace and mounting s4fs require, and can enforce the sandbox's CPU and
// memory limits. Costs three syscalls and one read of a cgroup control file.
func checkHost() error {
	// Require the s4fs module's device with effective-ID read-write access.
	if err := unix.Faccessat(unix.AT_FDCWD, s4fsDevicePath, unix.R_OK|unix.W_OK, unix.AT_EACCESS); err != nil {
		return errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "s4fs-ns needs %s: %v", s4fsDevicePath, err)
	}

	// Require CAP_SYS_ADMIN in the effective set.
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "s4fs-ns capability check: %v", err)
	}
	if data[unix.CAP_SYS_ADMIN/32].Effective&(1<<(unix.CAP_SYS_ADMIN%32)) == 0 {
		return errors.Wrap(forge_sandbox.ErrBackendUnavailable, "s4fs-ns needs CAP_SYS_ADMIN")
	}

	// Require cgroup v2 limits, so no sandbox runs unbounded.
	if err := os_container.CheckCgroupLimits(); err != nil {
		return errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "s4fs-ns needs cgroup limits: %v", err)
	}
	return nil
}
