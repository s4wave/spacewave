package s4wave_sandbox_reconciler

import (
	"testing"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
)

// TestIsUnsupportedHostBackend checks which start errors let another Worker
// claim a sandbox, and that a FAILED observation does not keep it on the
// Device that recorded it.
func TestIsUnsupportedHostBackend(t *testing.T) {
	r := &Reconciler{deviceKey: "devices/self"}
	running := s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING
	failed := s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED
	unavailable := errors.Wrap(forge_sandbox.ErrBackendUnavailable, "no /dev/s4fs")
	cases := []struct {
		name     string
		owner    string
		observed s4wave_sandbox.SandboxLifecycleState
		err      error
		want     bool
	}{
		{"unowned unavailable", "", failed, unavailable, true},
		{"other device running", "devices/other", running, unavailable, true},
		{"own live run", "devices/self", running, unavailable, false},
		{"own failed run", "devices/self", failed, unavailable, true},
		{"network mode", "", failed, errors.Wrap(forge_sandbox.ErrNetworkModeUnsupported, "mode 4"), true},
		{"capabilities", "", failed, errors.Wrap(forge_sandbox.ErrCapabilitiesUnmet, "gui_wayland"), true},
		{"policy", "", failed, errors.Wrap(forge_sandbox.ErrPolicyDenied, "denied"), true},
		{"other error", "", failed, errors.New("start exploded"), false},
	}
	for _, tc := range cases {
		sb := &s4wave_sandbox.Sandbox{DeviceKey: tc.owner, ObservedState: tc.observed}
		if got := r.isUnsupportedHostBackend(sb, tc.err); got != tc.want {
			t.Errorf("%s: isUnsupportedHostBackend = %v, want %v", tc.name, got, tc.want)
		}
	}
}
