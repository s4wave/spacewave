//go:build unix

package spacewave_cli

import (
	"path/filepath"
	"testing"
	"time"

	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
)

// TestDeviceReclaimAndReleaseCLI verifies that spacewave device reclaim and
// release work without a running daemon, persist unique hold IDs, and enforce
// expected hold-ID fencing.
func TestDeviceReclaimAndReleaseCLI(t *testing.T) {
	// Direct the hold file into an isolated temp directory.
	holdPath := filepath.Join(t.TempDir(), "host-reclaim.json")
	t.Setenv(device_reclaim.EnvHoldPath, holdPath)

	// Reclaim persists a held state with a unique HoldID.
	if err := runDeviceReclaim(nil, "cli-test", 100*time.Millisecond, "json"); err != nil {
		t.Fatalf("runDeviceReclaim: %v", err)
	}
	hold := device_reclaim.ReadHold(holdPath)
	if !hold.Held || hold.HoldID == "" || hold.Reason != "cli-test" {
		t.Fatalf("after reclaim = %+v", hold)
	}

	// Release with a stale hold ID refuses to clear the hold.
	if err := runDeviceRelease(nil, "wrong-id", "json"); err == nil {
		t.Fatal("expected stale hold-id release to fail")
	}
	if !device_reclaim.ReadHold(holdPath).Held {
		t.Fatal("stale release cleared hold")
	}

	// Release with the matching hold ID clears the hold cleanly.
	if err := runDeviceRelease(nil, hold.HoldID, "json"); err != nil {
		t.Fatalf("runDeviceRelease: %v", err)
	}
	if got := device_reclaim.ReadHold(holdPath); got.Held {
		t.Fatalf("after release = %+v, want Held=false", got)
	}
}
