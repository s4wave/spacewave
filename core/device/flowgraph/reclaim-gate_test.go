//go:build !js

package device_flowgraph

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
	"github.com/sirupsen/logrus"
)

// TestFollowHold follows the hold file through each of its states. The hold must
// reach a World that no Reconciler serves, keep the declaration of one that is
// served, and stop fill.
func TestFollowHold(t *testing.T) {
	// Hold the computer before the daemon starts, and declare one Worker.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	holdPath := filepath.Join(t.TempDir(), "config", "host-reclaim.json")
	hold, err := device_reclaim.Reclaim(holdPath, "")
	if err != nil {
		t.Fatal(err)
	}
	watch := NewForgeWorkerWatch()
	watch.Set("served", "devices/self", forgeWorkerDeclaration("worker/a"), nil)
	watch.FollowHold(ctx, logrus.NewEntry(logrus.New()), holdPath)
	if got := watch.Hold(); !got.Held || got.HoldID != hold.HoldID {
		t.Fatalf("hold is unknown when FollowHold returns: %+v", got)
	}

	// expect waits until both Worlds and fill follow the hold.
	r := &Reconciler{forgeWorker: watch}
	policy := &device_policy.DevicePolicy{FillPolicy: &device_policy.DeviceFillPolicy{FillEnabled: true, MaxFillQueueDepth: 2}}
	expect := func(held bool) {
		t.Helper()
		for _, engineID := range []string{"served", "unserved"} {
			value := &sdk_plugin_host.WatchForgeWorkerResponse{}
			for value.GetRevision() == 0 || value.GetHostHeld() != held {
				var err error
				if value, err = watch.WaitForgeWorker(ctx, engineID, value.GetRevision()); err != nil {
					t.Fatalf("World %s never saw held=%v: %v", engineID, held, err)
				}
			}
			if declared := len(value.GetDeclaration()) != 0; declared != (engineID == "served") {
				t.Fatalf("World %s declared=%v while held=%v", engineID, declared, held)
			}
		}
		if ready := r.nextFillReadiness(policy, nil, 0) != nil; ready == held {
			t.Fatalf("fill ready=%v while held=%v", ready, held)
		}
	}
	expect(true)

	// Release, damage and release the hold again.
	if _, err := device_reclaim.Release(holdPath, hold.HoldID); err != nil {
		t.Fatal(err)
	}
	expect(false)
	if err := os.WriteFile(holdPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	expect(true)
	if _, err := device_reclaim.Release(holdPath, ""); err != nil {
		t.Fatal(err)
	}
	expect(false)

	// Replace the directory under the watch, and require a later hold to arrive.
	dir := filepath.Dir(holdPath)
	if err := os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := device_reclaim.Reclaim(holdPath, ""); err != nil {
		t.Fatal(err)
	}
	expect(true)
}

// TestFollowHoldFailsClosed verifies that a hold which cannot be watched counts
// as held.
func TestFollowHoldFailsClosed(t *testing.T) {
	// Put a file where the directory of the hold should be.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	blocker := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	watch := NewForgeWorkerWatch()
	watch.FollowHold(ctx, logrus.NewEntry(logrus.New()), filepath.Join(blocker, "host-reclaim.json"))

	// Require the computer to be held until the directory can exist.
	hold := watch.Hold()
	for !hold.Held || !hold.Damaged {
		var err error
		if hold, err = watch.WaitHold(ctx, hold); err != nil {
			t.Fatalf("hold stayed %+v: %v", hold, err)
		}
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	for hold.Held {
		var err error
		if hold, err = watch.WaitHold(ctx, hold); err != nil {
			t.Fatalf("hold stayed %+v: %v", hold, err)
		}
	}
}
