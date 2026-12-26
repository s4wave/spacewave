//go:build !js

package device_flowgraph

import (
	"os"
	"path/filepath"
	"testing"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
)

// TestReconcilerHostReclaimGateDisablesFillAndFailsClosed verifies that the
// Reconciler reads the per-user hold file, disables fill readiness while held
// or when the hold file is damaged, and restores readiness after release.
func TestReconcilerHostReclaimGateDisablesFillAndFailsClosed(t *testing.T) {
	// Start with an enabled fill policy and no hold file.
	holdPath := filepath.Join(t.TempDir(), "host-reclaim.json")
	r := &Reconciler{
		hostReclaimPath: holdPath,
		hostReclaimed: func() bool {
			return device_reclaim.ReadHold(holdPath).Held
		},
	}
	policy := &device_policy.DevicePolicy{
		FillPolicy: &device_policy.DeviceFillPolicy{
			FillEnabled:       true,
			MaxFillQueueDepth: 2,
		},
	}
	if got := r.nextFillReadiness(policy, nil, 0); got == nil || !got.GetFillEnabled() {
		t.Fatalf("available nextFillReadiness = %+v, want fill enabled", got)
	}

	// Reclaiming immediately disables fill readiness.
	hold, err := device_reclaim.Reclaim(holdPath, "reclaim-test")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.nextFillReadiness(policy, nil, 0); got != nil {
		t.Fatalf("held nextFillReadiness = %+v, want nil", got)
	}

	// A damaged hold file fails closed (fill stays disabled).
	if err := os.WriteFile(holdPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := r.nextFillReadiness(policy, nil, 0); got != nil {
		t.Fatalf("damaged hold nextFillReadiness = %+v, want nil", got)
	}

	// Rewriting and releasing restores fill readiness.
	if err := device_reclaim.WriteHold(holdPath, hold); err != nil {
		t.Fatal(err)
	}
	if _, err := device_reclaim.Release(holdPath, hold.HoldID); err != nil {
		t.Fatal(err)
	}
	if got := r.nextFillReadiness(policy, nil, 0); got == nil || !got.GetFillEnabled() {
		t.Fatalf("released nextFillReadiness = %+v, want fill enabled", got)
	}
}
