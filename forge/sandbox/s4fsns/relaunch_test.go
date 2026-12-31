package sandbox_s4fsns

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	billy "github.com/go-git/go-billy/v6/memfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_container "github.com/s4wave/spacewave/os/container"
)

// newRelaunchRuntime returns a Runtime whose containers run exec instead of a
// real namespace, the directory of its mountpoints, and a request to start one.
func newRelaunchRuntime(t *testing.T, exec func(ctx context.Context)) (*Runtime, string, *forge_sandbox.StartRequest) {
	// Replace the namespace runner and skip the host probe.
	t.Helper()
	dir := t.TempDir()
	rt := NewRuntime(dir, nil)
	rt.hostCheck = nil
	rt.execFn = func(ctx context.Context, _ *os_container.ContainerSpec, _, _ unixfs.FSCursor, _ string) (*os_container.ExecResult, error) {
		exec(ctx)
		return &os_container.ExecResult{Cleanup: os_container.ExecCleanup{RuntimeStopped: true, UnmountedRoot: true}}, ctx.Err()
	}

	// Describe a small container over an empty root.
	root := unixfs_billy.NewBillyFSCursor(billy.New(), "")
	t.Cleanup(root.Release)
	return rt, dir, &forge_sandbox.StartRequest{
		RuntimeID:  "relaunch",
		RootCursor: root,
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/sleep", "30"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
		},
	}
}

// TestStartKeepsRunningInstance starts a second container under the runtime ID
// of a running one, and requires a Stop to end every container that ran.
func TestStartKeepsRunningInstance(t *testing.T) {
	// Count the containers that run.
	var running atomic.Int32
	rt, _, req := newRelaunchRuntime(t, func(ctx context.Context) {
		running.Add(1)
		<-ctx.Done()
		running.Add(-1)
	})
	ctx := t.Context()
	first, err := rt.Start(ctx, req)
	if err != nil {
		t.Fatal(err)
	}

	// Refuse the second launch.
	second, err := rt.Start(ctx, req)
	if err == nil {
		t.Error("a second container started under the ID of a running one")
	}

	// Stop the ID and require no container to be left.
	if _, err := rt.Stop(ctx, req.RuntimeID); err != nil {
		t.Fatal(err)
	}
	if second != nil {
		_, _, _ = second.Wait(ctx)
	}
	if got := running.Load(); got != 0 {
		t.Fatalf("containers left after the stop = %d, want 0", got)
	}
	_, _, _ = first.Wait(ctx)

	// The ID is free again after the stop.
	if _, err := rt.Start(ctx, req); err != nil {
		t.Fatalf("start after the stop: %v", err)
	}
	if _, err := rt.Stop(ctx, req.RuntimeID); err != nil {
		t.Fatal(err)
	}
}

// TestStartCleansExitedInstance starts a container again after one exited under
// its runtime ID without a stop, and requires the final stop to leave no
// directory of either.
func TestStartCleansExitedInstance(t *testing.T) {
	// Run a container that exits by itself.
	rt, dir, req := newRelaunchRuntime(t, func(context.Context) {})
	ctx := t.Context()
	first, err := rt.Start(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	// Start and stop another one under the same ID.
	if _, err := rt.Start(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Stop(ctx, req.RuntimeID); err != nil {
		t.Fatal(err)
	}

	// Require both containers' directories to be gone.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("directories left = %v, want none", entries)
	}
}
