package core_unixfs_linkedfolder

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	unixfs_linkedfolder "github.com/s4wave/spacewave/sdk/unixfs/linkedfolder"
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

// TestWatchDriveSignalsReplacedDrive replaces a Drive in one commit, so it
// returns at a lower revision than the watch read. The watch must signal it as
// it signals a later revision, and stay silent while the Drive is deleted.
func TestWatchDriveSignalsReplacedDrive(t *testing.T) {
	// Watch a Drive at its first revision.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	defer tb.Release()
	const key = "drive"
	write := func(change func(context.Context, world.WorldState) error) {
		t.Helper()
		if err := world.ExecTransaction(ctx, tb.Engine, true, change); err != nil {
			t.Fatal(err)
		}
	}
	create := func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, key, &bucket.ObjectRef{})
		world.ReleaseObjectState(obj)
		return err
	}
	remove := func(ctx context.Context, ws world.WorldState) error {
		_, err := ws.DeleteObject(ctx, key)
		return err
	}
	write(create)
	remote := make(chan struct{}, 1)
	watchCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c := &Controller{le: tb.Logger, conf: &unixfs_linkedfolder.Config{ObjectKey: key}}
		c.watchDrive(watchCtx, tb.Engine, remote)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Advance the Drive until the watch, which may still be starting, signals.
	expectSignal := func(what string, retry func()) {
		t.Helper()
		for range 100 {
			retry()
			select {
			case <-remote:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
		t.Fatalf("no signal for the %s Drive", what)
	}
	expectSignal("changed", func() {
		write(func(ctx context.Context, ws world.WorldState) error {
			obj, err := world.MustGetObject(ctx, ws, key)
			defer world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			_, err = obj.IncrementRev(ctx)
			return err
		})
	})

	// Replace it at its first revision, then delete it and create it again.
	write(func(ctx context.Context, ws world.WorldState) error {
		if err := remove(ctx, ws); err != nil {
			return err
		}
		return create(ctx, ws)
	})
	expectSignal("replaced", func() {})
	signals := func() (n int) {
		for {
			select {
			case <-remote:
				n++
			case <-time.After(200 * time.Millisecond):
				return n
			}
		}
	}
	signals() // Drain a repeated signal for the changes above.
	write(remove)
	if signals() != 0 {
		t.Fatal("signaled a deleted Drive")
	}
	write(create)
	expectSignal("new", func() {})
}
