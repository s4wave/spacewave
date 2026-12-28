//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
)

// States the tests below request and expect.
const (
	stateBooting      = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING
	stateRunning      = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING
	stateDormant      = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT
	stateFailed       = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED
	stateSnapshotting = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_SNAPSHOTTING
	stateRestoring    = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING
)

// endRunKey is the sandbox of an endRunTest.
const endRunKey = "sandbox/end"

// endRunTest is a World with one sandbox and the Devices that may run it.
type endRunTest struct {
	*testing.T
	tb *world_testbed.Testbed
}

// newEndRunTest creates the World and the sandbox.
func newEndRunTest(t *testing.T) *endRunTest {
	// Require the least that a fake backend offers.
	h := &endRunTest{T: t, tb: world_testbed.MustDefault(t, t.Context())}
	h.apply(s4wave_sandbox.NewCreateSandboxOp(endRunKey, "end", &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
	}, "", time.Now()))
	return h
}

// apply changes the World.
func (h *endRunTest) apply(op world.Operation) {
	h.Helper()
	if _, _, err := h.tb.WorldState.ApplyWorldOp(h.Context(), op, ""); err != nil {
		h.Fatal(err)
	}
}

// request asks for state.
func (h *endRunTest) request(state s4wave_sandbox.SandboxLifecycleState) {
	h.Helper()
	h.apply(s4wave_sandbox.NewSetSandboxStateOp(endRunKey, state, "", false, time.Now()))
}

// device returns the reconciler of a Device that runs sandboxes with rt.
func (h *endRunTest) device(name string, rt *fakeSandboxRuntime) *Reconciler {
	// Close it with the test.
	h.Helper()
	registry, err := forge_sandbox.NewRegistry(h.Context(), rt)
	if err != nil {
		h.Fatal(err)
	}
	r := New(logrus.NewEntry(logrus.New()), nil, h.tb.Engine, h.tb.WorldState, peer.ID("worker-peer"), "forge/worker/"+name, "device/"+name, registry, nil)
	h.Cleanup(func() { r.Close(context.Background()) })
	return r
}

// pass runs one pass of r, checks whether it failed, and requires the sandbox to
// be observed in want after it.
func (h *endRunTest) pass(r *Reconciler, wantErr bool, want s4wave_sandbox.SandboxLifecycleState) *s4wave_sandbox.Sandbox {
	// Run it.
	h.Helper()
	if _, err := r.ReconcilePass(h.Context()); (err != nil) != wantErr {
		h.Fatalf("pass: %v, want error %v", err, wantErr)
	}

	// Read the result.
	sandbox := h.read()
	if sandbox.GetObservedState() != want {
		h.Fatalf("sandbox is %s, want %s", sandbox.GetObservedState(), want)
	}
	return sandbox
}

// read returns the sandbox.
func (h *endRunTest) read() *s4wave_sandbox.Sandbox {
	// Look it up in the live World.
	h.Helper()
	sandbox, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](h.Context(), h.tb.WorldState, endRunKey)
	if err != nil {
		h.Fatal(err)
	}
	return sandbox
}

// counts requires rt to have been started, restored and stopped so often.
func (h *endRunTest) counts(rt *fakeSandboxRuntime, starts, restores, stops int) {
	// Compare every counter at once.
	h.Helper()
	rt.mtx.Lock()
	defer rt.mtx.Unlock()
	if rt.starts != starts || rt.restores != restores || rt.stops != stops {
		h.Fatalf("starts=%d restores=%d stops=%d, want %d, %d, %d", rt.starts, rt.restores, rt.stops, starts, restores, stops)
	}
}

// TestRequestAfterFailedStop asks for something else after a stop failed. The
// stop must finish first, since the runtime is half gone.
func TestRequestAfterFailedStop(t *testing.T) {
	for _, tc := range []struct {
		request, want    s4wave_sandbox.SandboxLifecycleState
		starts, restores int
	}{
		{stateBooting, stateRunning, 2, 0},
		{stateRestoring, stateRunning, 1, 1},
		{stateSnapshotting, stateDormant, 1, 0},
	} {
		t.Run(tc.request.String(), func(t *testing.T) {
			// Fail the stop.
			h, rt := newEndRunTest(t), &fakeSandboxRuntime{}
			r := h.device("a", rt)
			h.request(stateBooting)
			h.pass(r, false, stateRunning)
			h.request(stateDormant)
			rt.failStops(2)
			if got := h.pass(r, true, stateRunning).GetErrorMessage(); got != stopIncomplete {
				t.Fatalf("message = %q", got)
			}

			// Refuse the next request until the stop is done.
			h.request(tc.request)
			h.pass(r, true, stateRunning)
			h.counts(rt, 1, 0, 2)
			h.pass(r, false, tc.want)
			h.counts(rt, tc.starts, tc.restores, 3)
			if rt.snapshots != 0 {
				t.Fatal("snapshot of a stopped run")
			}
		})
	}
}

// TestRequestToRunAgain asks to run a sandbox that runs. The live run must
// answer, once per request, and an exit must still be reported.
func TestRequestToRunAgain(t *testing.T) {
	// Ask twice.
	h, rt := newEndRunTest(t), &fakeSandboxRuntime{exit: make(chan int)}
	r := h.device("a", rt)
	h.request(stateBooting)
	first := h.pass(r, false, stateRunning).GetRunGeneration()
	h.request(stateBooting)
	requested := h.read().GetRunGeneration()
	second := h.pass(r, false, stateRunning).GetRunGeneration()
	if requested <= first || second <= requested {
		t.Fatalf("generations = %d, %d, %d, want each larger", first, requested, second)
	}
	if third := h.pass(r, false, stateRunning).GetRunGeneration(); third != second {
		t.Fatalf("a pass without a request changed the generation from %d to %d", second, third)
	}

	// A quick stop and start is answered too.
	h.request(stateDormant)
	h.request(stateBooting)
	h.pass(r, false, stateRunning)
	h.counts(rt, 1, 0, 0)

	// End the run.
	rt.exit <- 1
	h.waitObserved(stateFailed)
	h.counts(rt, 1, 0, 1)
}

// waitObserved waits until the sandbox is observed in want.
func (h *endRunTest) waitObserved(want s4wave_sandbox.SandboxLifecycleState) *s4wave_sandbox.Sandbox {
	// Follow the World.
	h.Helper()
	ctx, cancel := context.WithTimeout(h.Context(), 20*time.Second)
	defer cancel()
	for {
		seqno, err := h.tb.WorldState.GetSeqno(ctx)
		if err != nil {
			h.Fatal(err)
		}
		sandbox := h.read()
		if sandbox.GetObservedState() == want {
			return sandbox
		}
		if _, err := h.tb.WorldState.WaitSeqno(ctx, seqno+1); err != nil {
			h.Fatalf("sandbox stays %s, want %s", sandbox.GetObservedState(), want)
		}
	}
}

// TestExitCleanupRetried ends a run whose cleanup fails at first. The reconciler
// must try again, although the World does not change, and report the exit and the
// lost writes only then.
func TestExitCleanupRetried(t *testing.T) {
	// Run the sandbox and keep it from starting again.
	h, rt := newEndRunTest(t), &fakeSandboxRuntime{exit: make(chan int), lostWrites: "/work: input/output error"}
	r := h.device("a", rt)
	h.request(stateBooting)
	h.pass(r, false, stateRunning)

	// Fail the cleanup in the watcher and in the first pass.
	rt.failStops(2)
	stop := startRun(t, r)
	rt.exit <- 1
	got := h.waitObserved(stateFailed).GetErrorMessage()
	if !strings.Contains(got, "non-zero") || !strings.Contains(got, rt.lostWrites) {
		t.Fatalf("message = %q", got)
	}

	// Let the loop observe the FAILED record and verify it does not restart.
	time.Sleep(100 * time.Millisecond)
	stop()
	if gotState := h.read().GetObservedState(); gotState != stateFailed {
		t.Fatalf("sandbox is %s, want %s", gotState, stateFailed)
	}
	h.counts(rt, 1, 0, 3)

	// A declaration change or pass must not restart the ended generation.
	r.NotifyDeclarationChanged()
	h.pass(r, false, stateFailed)
	h.counts(rt, 1, 0, 3)

	// A new start request advances RunGeneration and starts cleanly.
	h.request(stateBooting)
	h.pass(r, false, stateRunning)
	h.counts(rt, 2, 0, 3)
}

// TestCleanExitDoesNotRestart verifies that a sandbox whose program exits
// cleanly stays DORMANT until a new start request advances RunGeneration.
func TestCleanExitDoesNotRestart(t *testing.T) {
	// Start the sandbox and let Run watch for its exit.
	h, rt := newEndRunTest(t), &fakeSandboxRuntime{exit: make(chan int)}
	r := h.device("a", rt)
	h.request(stateBooting)
	h.pass(r, false, stateRunning)
	stop := startRun(t, r)

	// End the run cleanly and verify Run does not restart it.
	rt.exit <- 0
	h.waitObserved(stateDormant)
	time.Sleep(100 * time.Millisecond)
	stop()
	if gotState := h.read().GetObservedState(); gotState != stateDormant {
		t.Fatalf("sandbox is %s, want %s", gotState, stateDormant)
	}
	h.counts(rt, 1, 0, 1)

	// A pass or declaration change must keep the sandbox DORMANT.
	r.NotifyDeclarationChanged()
	h.pass(r, false, stateDormant)
	h.counts(rt, 1, 0, 1)

	// A new start request advances RunGeneration and starts cleanly.
	h.request(stateBooting)
	h.pass(r, false, stateRunning)
	h.counts(rt, 2, 0, 1)
}

// instance returns the live run of r.
func (h *endRunTest) instance(r *Reconciler) *managedSandbox {
	// Look it up as a pass does.
	h.Helper()
	r.mtx.Lock()
	defer r.mtx.Unlock()
	inst := r.active[endRunKey]
	if inst == nil {
		h.Fatal("no live run")
	}
	return inst
}

// TestExitReportedOnce has a pass finish a run that watchExit already reported as
// failed. The pass found the run before the report, and must not call it stopped.
func TestExitReportedOnce(t *testing.T) {
	// Have a pass look at the live run.
	h, rt := newEndRunTest(t), &fakeSandboxRuntime{exit: make(chan int)}
	r := h.device("a", rt)
	h.request(stateBooting)
	seen := h.pass(r, false, stateRunning)
	inst := h.instance(r)

	// Report the exit before the pass goes on.
	rt.exit <- 1
	want := h.waitObserved(stateFailed)
	if replaced, err := r.finishRun(t.Context(), seen, inst); err != nil || replaced {
		t.Fatalf("finish = %v, %v", replaced, err)
	}
	if got := h.read(); !got.EqualVT(want) {
		t.Fatalf("sandbox is %s %q, want %s %q", got.GetObservedState(), got.GetErrorMessage(), want.GetObservedState(), want.GetErrorMessage())
	}
}

// TestExitDuringPass has watchExit and a pass finish the same failed run at once.
// Either may report it, and both must leave it failed.
func TestExitDuringPass(t *testing.T) {
	h, rt := newEndRunTest(t), &fakeSandboxRuntime{exit: make(chan int), stopping: make(chan struct{})}
	r := h.device("a", rt)
	for range 25 {
		// Run it.
		h.request(stateBooting)
		seen := h.pass(r, false, stateRunning)
		inst := h.instance(r)

		// Join the watcher once it has the exit and stops the runtime.
		rt.exit <- 1
		<-rt.stopping
		if replaced, err := r.finishRun(t.Context(), seen, inst); err != nil || replaced {
			t.Fatalf("finish = %v, %v", replaced, err)
		}
		if got := h.waitObserved(stateFailed).GetErrorMessage(); !strings.Contains(got, "non-zero") {
			t.Fatalf("message = %q", got)
		}
	}
}

// TestOtherDeviceLeavesRunAlone has a second Device see each request for a
// sandbox that the first one runs.
func TestOtherDeviceLeavesRunAlone(t *testing.T) {
	// Run it on the first Device.
	h, rt, otherRT := newEndRunTest(t), &fakeSandboxRuntime{}, &fakeSandboxRuntime{}
	r, other := h.device("a", rt), h.device("b", otherRT)
	h.request(stateBooting)
	h.pass(r, false, stateRunning)
	h.pass(other, false, stateRunning)

	// Only the first one can say that it stopped.
	h.request(stateDormant)
	h.pass(other, false, stateRunning)
	h.pass(r, false, stateDormant)
	h.counts(rt, 1, 0, 1)
	h.counts(otherRT, 0, 0, 0)

	// Then the other one can run it.
	h.request(stateBooting)
	h.pass(other, false, stateRunning)
	h.counts(otherRT, 1, 0, 0)
}

// TestSuspend suspends a Device that runs a sandbox. The run must stop without a
// failure, no pass may start another, and Resume must run the sandbox again.
func TestSuspend(t *testing.T) {
	// Run the sandbox, and end its guest as each stop begins, as a real one does.
	h := newEndRunTest(t)
	rt := &fakeSandboxRuntime{exit: make(chan int, 1)}
	r := h.device("a", rt)
	h.request(stateBooting)
	h.pass(r, false, stateRunning)

	// Fail the first stop, and require a pass while suspended to finish it.
	rt.failStops(1)
	if err := r.Suspend(h.Context()); err == nil {
		t.Fatal("Suspend hid the sandbox that did not stop")
	}
	rt.exit <- 137
	h.pass(r, false, stateRunning)
	h.counts(rt, 1, 0, 2)

	// Start nothing while suspended.
	h.pass(r, false, stateRunning)
	h.counts(rt, 1, 0, 2)

	// Run it again. The ended run took the exit code unless it saw its context
	// end first, and a code left behind would end the next run.
	select {
	case <-rt.exit:
	default:
	}
	r.Resume()
	h.pass(r, false, stateRunning)
	h.counts(rt, 2, 0, 2)
}

// TestSuspendRunningLoop suspends and resumes the loop that a Worker runs.
func TestSuspendRunningLoop(t *testing.T) {
	// Start the loop, and wait for the sandbox.
	h, rt := newEndRunTest(t), &fakeSandboxRuntime{}
	r := h.device("a", rt)
	ctx, cancel := context.WithCancel(h.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	h.request(stateBooting)

	// waitStarts waits until the runtime was started so often.
	waitStarts := func(want int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			rt.mtx.Lock()
			starts := rt.starts
			rt.mtx.Unlock()
			if starts == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("started %d times, want %d", starts, want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitStarts(1)

	// Suspend it, and change the World, which must start nothing.
	if err := r.Suspend(ctx); err != nil {
		t.Fatal(err)
	}
	h.request(stateBooting)
	time.Sleep(50 * time.Millisecond)
	h.counts(rt, 1, 0, 1)

	// Resume it without another change of the World.
	r.Resume()
	waitStarts(2)
}
