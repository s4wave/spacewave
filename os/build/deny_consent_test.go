package os_build_test

import (
	"context"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// denyConsent refuses every sandbox execution request with ErrPolicyDenied.
type denyConsent struct{}

// CheckConsent denies execution for the requested backend and Space.
func (denyConsent) CheckConsent(_ context.Context, spaceID, backendID string, _ *forge_sandbox.SandboxSpec) error {
	return errors.Wrapf(forge_sandbox.ErrPolicyDenied, "denied backend %q for space %q", backendID, spaceID)
}

// _ is a type assertion
var _ forge_sandbox.PolicyConsent = denyConsent{}
