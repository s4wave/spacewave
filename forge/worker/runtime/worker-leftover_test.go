//go:build !tinygo

package forge_worker_runtime

import (
	"testing"

	"github.com/pkg/errors"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
)

// TestWorkerAdmissionRetriesFailedStop releases a runtime whose stop fails or
// does not confirm, and requires the next renewals to stop it and credit its
// capacity while the Worker keeps admitting work.
func TestWorkerAdmissionRetriesFailedStop(t *testing.T) {
	for _, tc := range []struct {
		// name identifies how the stops end before one confirms.
		name string
		// fail makes the next two stops not confirm.
		fail func(stopper *admissionStopper)
	}{
		{name: "failed", fail: func(stopper *admissionStopper) { stopper.failOnce, stopper.unconfirmedStops = true, 1 }},
		{name: "unconfirmed", fail: func(stopper *admissionStopper) { stopper.unconfirmedStops = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Run one job that holds most of the Worker.
			admission, stopper, _ := newWorkerAdmissionTestbed(t)
			ctx := t.Context()
			grant, err := reserveDocker(t, admission, ctx, "exec/a", &forge_lib_docker.Config{Image: "img", MilliCpu: 1500, MemoryBytes: 1 << 20})
			if err != nil {
				t.Fatal(err)
			}
			if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
				t.Fatal(err)
			}

			// End it with a stop that does not confirm, which keeps its debit.
			tc.fail(stopper)
			_ = grant.Release(ctx)
			reserved := func() uint64 {
				t.Helper()
				capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
				if err != nil {
					t.Fatal(err)
				}
				return capacity.MilliCpuReserved
			}
			if got := reserved(); got != 1500 {
				t.Fatalf("reserved after the failed stop = %d, want 1500", got)
			}

			// The first renewal reports the stop that stays pending.
			if err := admission.Renew(ctx); !errors.Is(err, ErrWorkerStopPending) {
				t.Fatalf("renewal with a pending stop = %v, want ErrWorkerStopPending", err)
			}

			// The second one stops the runtime and credits the capacity.
			if err := admission.Renew(ctx); err != nil {
				t.Fatal(err)
			}
			if got := reserved(); got != 0 {
				t.Fatalf("reserved after the renewals = %d, want 0", got)
			}
			if got := len(stopper.stopped); got != 3 {
				t.Fatalf("stops = %d, want 3", got)
			}

			// A settled stop is not tried again.
			if err := admission.Renew(ctx); err != nil {
				t.Fatal(err)
			}
			if got := len(stopper.stopped); got != 3 {
				t.Fatalf("stops after the credit = %d, want 3", got)
			}
		})
	}
}
