package core_unixfs_linkedfolder

import (
	"testing"

	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/sirupsen/logrus"
)

// TestIndexProgressShowsCounts checks that a full sync shows its file and byte
// counts in the node's detail, at most once per indexCountsInterval.
func TestIndexProgressShowsCounts(t *testing.T) {
	// Start a full sync on a controller with no World.
	c := &Controller{le: logrus.NewEntry(logrus.New())}
	c.showIndexing()
	expectStatus(t, c, "indexing; 0 files, 0 bytes")

	// Show the first batch's counts at once.
	if err := c.indexProgress(3, 4096); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, c, "indexing; 3 files, 4096 bytes")

	// Keep the shown counts through a batch inside the interval.
	if err := c.indexProgress(5, 8192); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, c, "indexing; 3 files, 4096 bytes")

	// Show the counts of a batch once the interval passed.
	l := c.status.Lock()
	c.countsShownAt = c.countsShownAt.Add(-indexCountsInterval)
	l.Unlock()
	if err := c.indexProgress(7, 1<<20); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, c, "indexing; 7 files, 1048576 bytes")

	// Show a restarted full sync from zero.
	c.showIndexing()
	if err := c.indexProgress(1, 1); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, c, "indexing; 1 files, 1 bytes")
}

// expectStatus fails t unless c shows an active node with detail.
func expectStatus(t *testing.T, c *Controller, detail string) {
	t.Helper()
	state, got, _ := c.GetNodeStatus()
	if state != s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE || got != detail {
		t.Fatalf("status %v %q, want active %q", state, got, detail)
	}
}
