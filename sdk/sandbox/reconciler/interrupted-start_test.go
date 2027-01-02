//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// suspendedStartRuntime is a backend whose first start ends its pass as Suspend
// does, either by failing or by returning a runtime too late.
type suspendedStartRuntime struct {
	fakeSandboxRuntime
	// reconciler is the one the first start interrupts.
	reconciler *Reconciler
	// fail has the interrupted start return the error of its context.
	fail bool
}

// Start suspends the reconciler from within the first start.
func (s *suspendedStartRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Start every later run normally.
	r := s.reconciler
	s.reconciler = nil
	if r == nil {
		return s.fakeSandboxRuntime.Start(ctx, req)
	}

	// End the pass the way Suspend does before it waits for it.
	r.mtx.Lock()
	r.suspended = true
	r.endRunCtx()
	r.runCtx, r.endRunCtx = nil, nil
	r.mtx.Unlock()
	if s.fail {
		return nil, ctx.Err()
	}
	return s.fakeSandboxRuntime.Start(ctx, req)
}

// newSuspendedStart runs the pass that rt interrupts while it starts the sandbox.
func newSuspendedStart(h *endRunTest, rt *suspendedStartRuntime) *Reconciler {
	// Host the sandbox on rt.
	h.Helper()
	registry, err := forge_sandbox.NewRegistry(h.Context(), rt)
	if err != nil {
		h.Fatal(err)
	}
	r := New(logrus.NewEntry(logrus.New()), nil, h.tb.Engine, h.tb.WorldState, peer.ID("worker-peer"), "forge/worker/a", "device/a", registry, nil)
	h.Cleanup(func() { r.Close(context.Background()) })
	rt.reconciler = r

	// Interrupt the pass after it recorded BOOTING.
	h.request(stateBooting)
	_, _ = r.ReconcilePass(r.passContext(h.Context()))
	if got := h.read().GetObservedState(); got != stateBooting {
		h.Fatalf("sandbox is %s, want %s", got, stateBooting)
	}
	return r
}

// TestResumeRestartsInterruptedStart suspends a Device while it starts a sandbox.
// Resume must start it, not report it as left by a dead daemon.
func TestResumeRestartsInterruptedStart(t *testing.T) {
	for name, fail := range map[string]bool{"failed": true, "started": false} {
		t.Run(name, func(t *testing.T) {
			h, rt := newEndRunTest(t), &suspendedStartRuntime{fail: fail}
			r := newSuspendedStart(h, rt)
			if err := r.Suspend(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.Resume()
			h.pass(r, false, stateRunning)
		})
	}
}

// TestInterruptedStartKeepsUnstoppedRuntime fails the stop of a runtime that
// came up after its pass was cancelled. The reconciler must stop it again.
func TestInterruptedStartKeepsUnstoppedRuntime(t *testing.T) {
	// Leave the runtime of the interrupted start running.
	h, rt := newEndRunTest(t), &suspendedStartRuntime{}
	rt.failStops(1)
	r := newSuspendedStart(h, rt)
	h.counts(&rt.fakeSandboxRuntime, 1, 0, 1)

	// Stop it when Suspend finds it.
	if err := r.Suspend(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.counts(&rt.fakeSandboxRuntime, 1, 0, 2)
}
