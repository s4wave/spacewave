package os_kconfig_sandbox

import (
	"errors"
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// TestAdmissionRequiresSpace rejects missing identity before inspecting a backend.
func TestAdmissionRequiresSpace(t *testing.T) {
	for _, id := range []string{"", " "} {
		eng := NewEngine(Config{SpaceID: id, Consent: makePolicyGate(fixtureSpaceID)})
		if err := eng.checkAdmission(t.Context(), nil); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
			t.Fatalf("space %q: expected policy denial, got %v", id, err)
		}
	}
}
