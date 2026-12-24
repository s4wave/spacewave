//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"
	"testing"
	"time"

	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// newOrphanReconciler returns a Reconciler over a World that has changed and
// holds no sandbox, which tracks one instance rt runs. The first pass that reads
// the World stops that instance. The engine can fail reads on request.
func newOrphanReconciler(t *testing.T, rt *fakeSandboxRuntime) (*Reconciler, *unreliableEngine) {
	// Set up block storage.
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.StandardLogger())
	btb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(btb.Release)

	// Set up an in-memory World on it.
	tb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Advance the World past the seqno a new Reconciler waits for.
	if _, _, err := unixfs_world.FsInit(ctx, tb.WorldState, "", "fs/root", unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	// Track an instance whose object does not exist.
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	engine := &unreliableEngine{Engine: tb.Engine}
	r := New(le, nil, engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/test", reg, nil)
	r.active["sandbox/gone"] = &managedSandbox{objectKey: "sandbox/gone", runtimeID: "gone-g1", runtime: rt}
	return r, engine
}

// startRun runs r until the returned func is called, which waits for Run to
// return.
func startRun(t *testing.T, r *Reconciler) func() {
	// Run in the background.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()

	// Hand the caller the stop.
	return func() {
		cancel()
		<-done
	}
}

// waitStopped fails the test unless stopped closes in time.
func waitStopped(t *testing.T, stopped <-chan struct{}) {
	t.Helper()
	select {
	case <-stopped:
	case <-time.After(20 * time.Second):
		t.Fatal("deleted sandbox was not stopped")
	}
}

// TestReconcilerRunRetriesFailedStop verifies Run stops a deleted sandbox whose
// first stop failed, although the World does not change again.
func TestReconcilerRunRetriesFailedStop(t *testing.T) {
	// Fail the first stop, and let Run retry it.
	stopped := make(chan struct{})
	r, _ := newOrphanReconciler(t, &fakeSandboxRuntime{stopFail: 1, stopped: stopped})
	defer startRun(t, r)()
	waitStopped(t, stopped)
}

// TestReconcilerRunBacksOffFailedReads verifies Run waits between passes that
// cannot open the World, although the World is ahead of the last seqno it read,
// and that a declaration change ends the wait.
func TestReconcilerRunBacksOffFailedReads(t *testing.T) {
	// Run against a World that cannot be opened.
	stopped := make(chan struct{})
	r, engine := newOrphanReconciler(t, &fakeSandboxRuntime{stopped: stopped})
	engine.failOpen.Store(true)
	defer startRun(t, r)()

	// Expect passes after 0 s and 1 s, and the next one at 3 s.
	<-time.After(2 * time.Second)
	if n := engine.failedOpens.Load(); n < 1 || n > 3 {
		t.Fatalf("passes in 2 s = %d, want the backoff to allow 2", n)
	}

	// Wake Run early once reads work.
	engine.failOpen.Store(false)
	r.NotifyDeclarationChanged()
	waitStopped(t, stopped)
}

// TestReconcilerCloseStopsAfterCancelledPass verifies Close stops an instance
// that a cancelled pass was stopping, as when the Worker shuts down just after
// someone deletes a sandbox.
func TestReconcilerCloseStopsAfterCancelledPass(t *testing.T) {
	// Cancel the pass before the runtime stops.
	stopped := make(chan struct{})
	r, _ := newOrphanReconciler(t, &fakeSandboxRuntime{stopped: stopped})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.stopDeleted(ctx, nil, nil); err == nil {
		t.Fatal("a cancelled stop reported success")
	}

	// Close the Reconciler with a live context, as its owner does.
	r.Close(t.Context())
	select {
	case <-stopped:
	default:
		t.Fatal("Close left the deleted sandbox running")
	}
}
