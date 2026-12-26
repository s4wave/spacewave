//go:build unix

package spacewave_cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// TestHostReclaimStatusNeverClaimsFree verifies that a held computer never
// reads as free, and that the status names a record that proves nothing.
func TestHostReclaimStatusNeverClaimsFree(t *testing.T) {
	// Hold the computer without any process record.
	holdPath := filepath.Join(t.TempDir(), "host-reclaim.json")
	t.Setenv(device_reclaim.EnvHoldPath, holdPath)
	if _, err := device_reclaim.Reclaim(holdPath, ""); err != nil {
		t.Fatal(err)
	}
	status := readHostReclaimStatus()
	if status.State != hostReclaimHeld || status.Summary != "Held (cannot confirm all processes stopped)" || len(status.Remaining) != 0 {
		t.Fatalf("status without records = %+v", status)
	}

	// Leave a truncated record, as a full disk does.
	dir := device_reclaim.DefaultProcessStoreDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "forge-7.json"), []byte(`{"pid":7`), 0o600); err != nil {
		t.Fatal(err)
	}
	named := func(remaining string) bool { return strings.Contains(remaining, "forge-7.json") }
	if status := readHostReclaimStatus(); !slices.ContainsFunc(status.Remaining, named) {
		t.Fatalf("status hides the corrupt record: %+v", status)
	}
}
