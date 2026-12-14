//go:build linux

package unixfs_mount_fuse

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/db/background"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/unixfs/fuse"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	unixfs_world_testbed "github.com/s4wave/spacewave/db/unixfs/world/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

// TestControllerFillsAfterPrefetch mounts a tree read-only with a whole-tree
// fill and checks that the mount serves while the prefetch list blocks, that
// the fill runs once the list returns, and that stopping the controller
// releases the fill.
func TestControllerFillsAfterPrefetch(t *testing.T) {
	// Require a kernel FUSE device.
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("no /dev/fuse")
	}
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())

	// Start a bus that runs background jobs.
	tb, err := hydra_testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(background.NewFactory(tb.Bus))

	// Create the tree and write a file to it.
	wtb, err := world_testbed.NewTestbed(tb)
	if err != nil {
		t.Fatal(err)
	}
	rootHandle, err := unixfs_world_testbed.InitTestbed(wtb, "test/fuse-fill", true)
	if err != nil {
		t.Fatal(err)
	}
	defer rootHandle.Release()
	if err := rootHandle.MknodWithContent(ctx, "more.bin", unixfs.NewFSCursorNodeType_File(), 4, strings.NewReader("data"), 0o644, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Open the tree reading with a given context, for the mount and the fill.
	ws := world.NewEngineWorldState(wtb.Engine, true)
	open := func(ctx context.Context) (*unixfs.FSHandle, error) {
		return unixfs.NewFSHandle(unixfs_world.NewFSCursorWithContext(ctx, le, ws, "test/fuse-fill", unixfs_world.FSType_FSType_FS_NODE, nil, false))
	}
	mountHandle, err := open(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Initialize the controller with the mount's handle and the fill.
	mountPath := filepath.Join(t.TempDir(), "mnt")
	ctrl := NewController(tb.Bus, le, &Config{MountPath: mountPath, ReadOnly: true})
	if err := ctrl.InitUnixFSMountController(ctx, mountHandle); err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()

	// Fill after a prefetch list that blocks until the test releases it.
	letPrefetch := make(chan struct{})
	ctrl.SetTreeFill(&fuse.TreeFill{
		Key:  "test/fuse-fill",
		Open: open,
		Prefetch: func(ctx context.Context) error {
			select {
			case <-letPrefetch:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})

	// Run the controller.
	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	executed := make(chan error, 1)
	go func() {
		executed <- ctrl.Execute(execCtx)
	}()

	// The mount serves while the prefetch list blocks.
	waitCtx, waitCancel := context.WithTimeout(ctx, 10*time.Second)
	defer waitCancel()
	if err := ctrl.WaitUnixFSMounted(waitCtx); err != nil {
		t.Fatalf("the mount did not serve while the prefetch list blocked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mountPath, "more.bin")); err != nil {
		t.Fatal(err)
	}
	if n := fillJobs(tb.Bus); n != 0 {
		t.Fatalf("%d fill jobs before the prefetch list returned", n)
	}

	// Once the list returns, the fill registers and finishes.
	close(letPrefetch)
	deadline := time.Now().Add(10 * time.Second)
	for fillJobs(tb.Bus) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the fill did not register after the prefetch list")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Wait for the fill to report done.
	noop := func(context.Context) error { return nil }
	_, _, ref, err := bus.ExecWaitValue(waitCtx, tb.Bus, background.NewRunJob(fuse.TreeFillKey("test/fuse-fill"), noop), nil, nil, func(s *background.JobState) (bool, error) {
		return s.GetDone() != nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ref.Release()

	// Stopping the controller releases the fill before it unmounts.
	cancel()
	<-executed
	if n := fillJobs(tb.Bus); n != 0 {
		t.Fatalf("%d fill jobs after the controller stopped", n)
	}
}

// fillJobs counts the background jobs registered on b.
func fillJobs(b bus.Bus) int {
	var n int
	for _, inst := range b.GetDirectives() {
		if _, ok := inst.GetDirective().(background.RunJob); ok {
			n++
		}
	}
	return n
}
