package forge_sandbox

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
)

// PolicyConsent checks whether local DevicePolicy permits running a sandbox
// backend for a given Space.
type PolicyConsent interface {
	// CheckConsent returns nil when local policy allows backendID for spaceID
	// under spec, or ErrPolicyDenied otherwise.
	CheckConsent(ctx context.Context, spaceID string, backendID string, spec *SandboxSpec) error
}

// DevicePolicyGate enforces local DevicePolicy consent for sandbox execution.
type DevicePolicyGate struct {
	// snapshot reads the current daemon-local DevicePolicy snapshot.
	snapshot func() *device_policy.DevicePolicy
	// allowedBackends restricts which sandbox backends this Device permits.
	// When empty, no backend is permitted until explicitly approved.
	allowedBackends []string
	// requireServedSpace requires spaceID to appear in DevicePolicy.ServedSpace
	// when spaceID is non-empty.
	requireServedSpace bool
}

// NewDevicePolicyGate constructs a consent gate backed by snapshot and the
// operator-approved backend allow list.
func NewDevicePolicyGate(
	snapshot func() *device_policy.DevicePolicy,
	allowedBackends []string,
	requireServedSpace bool,
) *DevicePolicyGate {
	return &DevicePolicyGate{
		snapshot:           snapshot,
		allowedBackends:    slices.Clone(allowedBackends),
		requireServedSpace: requireServedSpace,
	}
}

// CheckConsent verifies that local DevicePolicy permits backendID and spaceID.
func (g *DevicePolicyGate) CheckConsent(_ context.Context, spaceID string, backendID string, _ *SandboxSpec) error {
	// Require an operator-approved backend list containing backendID.
	if g == nil || !slices.Contains(g.allowedBackends, backendID) {
		return errors.Wrapf(ErrPolicyDenied, "backend %q is not approved by local DevicePolicy", backendID)
	}

	// Enforce served-Space consent when a Space ID is supplied.
	if g.requireServedSpace && spaceID != "" {
		if g.snapshot == nil {
			return errors.Wrapf(ErrPolicyDenied, "device policy snapshot unavailable for space %q", spaceID)
		}
		policy := g.snapshot()
		if policy == nil || !policy.ServesSpace(spaceID) {
			return errors.Wrapf(ErrPolicyDenied, "space %q is not approved in local DevicePolicy", spaceID)
		}
	}
	return nil
}

// CheckHostAccess refuses, with ErrPolicyDenied, a spec that names a host
// program, or a host path or the host network that host does not grant, for a
// run on backendID.
func CheckHostAccess(spec *SandboxSpec, backendID string, host *forge_hostaccess.Policy) error {
	// Check the root. The bwrap backend uses the host's root for a spec that
	// names none.
	if root := spec.GetRoot(); root.GetHost() != nil {
		if err := host.CheckRead(root.GetHost().GetHostPath()); err != nil {
			return errors.Wrapf(ErrPolicyDenied, "root: %v", err)
		}
	} else if root.GetSource() == nil && backendID == BackendBwrap {
		if err := host.CheckRead("/"); err != nil {
			return errors.Wrapf(ErrPolicyDenied, "root: %v", err)
		}
	}

	// User-mode NAT reaches the host's loopback services, as the host network
	// does.
	if spec.EffectiveNetworkMode() == NetworkMode_NETWORK_MODE_INTERNET {
		if err := host.CheckNetwork("host"); err != nil {
			return errors.Wrapf(ErrPolicyDenied, "network_mode internet: %v", err)
		}
	}

	// Check each mount that a backend binds from the host. The other kinds name
	// no host path: the Worker picks a cache's directory itself.
	for _, m := range spec.GetMounts() {
		switch m.GetKind() {
		case MountKind_MOUNT_KIND_TMPFS, MountKind_MOUNT_KIND_UNIXFS, MountKind_MOUNT_KIND_CACHE, MountKind_MOUNT_KIND_GIT_DIR:
			continue
		}
		check := host.CheckWrite
		if m.GetReadOnly() {
			check = host.CheckRead
		}
		if err := check(m.GetSource()); err != nil {
			return errors.Wrapf(ErrPolicyDenied, "mount %s: %v", m.GetTarget(), err)
		}
	}
	return checkBackendHostAccess(spec, host)
}

// checkBackendHostAccess checks the programs and host paths in spec's
// backend-specific settings.
func checkBackendHostAccess(spec *SandboxSpec, host *forge_hostaccess.Policy) error {
	// The Worker finds its own sandbox programs.
	if path := spec.GetBwrap().GetBwrapPath(); path != "" {
		return errors.Wrapf(ErrPolicyDenied, "bwrap_path %q: the Worker selects its own bwrap", path)
	}
	if path := spec.GetKvmQemu().GetQemuPath(); path != "" {
		return errors.Wrapf(ErrPolicyDenied, "qemu_path %q: the Worker selects its own QEMU", path)
	}
	if err := host.CheckDockerCLI(spec.GetDocker().GetDockerPath(), spec.GetDocker().GetDockerEnv()); err != nil {
		return errors.Wrapf(ErrPolicyDenied, "docker: %v", err)
	}

	// The guest reads its boot files.
	for _, path := range []string{spec.GetKvmQemu().GetKernelPath(), spec.GetKvmQemu().GetInitramfsPath()} {
		if path == "" {
			continue
		}
		if err := host.CheckRead(path); err != nil {
			return errors.Wrapf(ErrPolicyDenied, "kvm_qemu: %v", err)
		}
	}

	// The guest or its backend writes its disks, sockets and cgroup.
	for _, path := range []string{
		spec.GetKvmQemu().GetDiskPath(),
		spec.GetKvmQemu().GetConfigDiskPath(),
		spec.GetKvmQemu().GetGuestBridgeSocket(),
		spec.GetBwrap().GetSpaceSocketPath(),
		spec.GetS4FsNs().GetSpaceSocketPath(),
		spec.GetS4FsNs().GetGuestBridgeSocket(),
		spec.GetS4FsNs().GetCgroupPath(),
	} {
		if path == "" {
			continue
		}
		if err := host.CheckWrite(path); err != nil {
			return errors.Wrapf(ErrPolicyDenied, "%s: %v", spec.PinnedBackendID(), err)
		}
	}
	return nil
}

// _ is a type assertion
var _ PolicyConsent = (*DevicePolicyGate)(nil)
