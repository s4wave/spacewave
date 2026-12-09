package forge_sandbox

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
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

// _ is a type assertion
var _ PolicyConsent = (*DevicePolicyGate)(nil)
