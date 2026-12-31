//go:build !tinygo

package forge_worker_runtime

import (
	"context"
	"testing"

	"github.com/pkg/errors"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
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

// TestWorkerAdmissionReservesPastFailedStop runs an Execution again whose first
// runtime did not stop, through the Docker and the sandbox admission, and
// requires the second run to launch its own runtime after the first stopped.
func TestWorkerAdmissionReservesPastFailedStop(t *testing.T) {
	// run is what both kinds of reservation offer a target.
	type run struct {
		launch  func(started *[]string) error
		release func() error
	}
	for _, tc := range []struct {
		// name is the reserved backend.
		name string
		// reserve reserves for the Execution at key.
		reserve func(ctx context.Context, w *WorkerAdmission, key string) (run, error)
	}{
		{name: "docker", reserve: func(ctx context.Context, w *WorkerAdmission, key string) (run, error) {
			grant, err := w.Reserve(ctx, key, &forge_lib_docker.Config{Image: "img", MilliCpu: 1500, MemoryBytes: 1 << 20}, noWaiting)
			if err != nil {
				return run{}, err
			}
			return run{
				launch: func(started *[]string) error {
					return grant.Launch(ctx, func(name string) error {
						*started = append(*started, name)
						return nil
					})
				},
				release: func() error { return grant.Release(ctx) },
			}, nil
		}},
		{name: "sandbox", reserve: func(ctx context.Context, w *WorkerAdmission, key string) (run, error) {
			spec := &forge_sandbox.SandboxSpec{MilliCpu: 1500, MemoryBytes: 1 << 20}
			grant, err := w.SandboxAdmission().Reserve(ctx, key, "docker", spec, noWaiting)
			if err != nil {
				return run{}, err
			}
			return run{
				launch: func(started *[]string) error {
					return grant.Launch(ctx, func(id string) (*forge_runtime.BackendRuntimeIdentity, error) {
						*started = append(*started, id)
						return &forge_runtime.BackendRuntimeIdentity{Backend: "docker", Id: id}, nil
					})
				},
				release: func() error {
					_, err := grant.Release(ctx)
					return err
				},
			}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Create the Execution and launch its first runtime.
			admission, stopper, _ := newWorkerAdmissionTestbed(t)
			ctx := t.Context()
			const key = "exec/a"
			created, err := reserveDocker(t, admission, ctx, key, &forge_lib_docker.Config{Image: "img", MilliCpu: 100, MemoryBytes: 1 << 20})
			if err != nil {
				t.Fatal(err)
			}
			if err := created.Release(ctx); err != nil {
				t.Fatal(err)
			}
			var started []string
			first, err := tc.reserve(ctx, admission, key)
			if err != nil {
				t.Fatal(err)
			}
			if err := first.launch(&started); err != nil {
				t.Fatal(err)
			}

			// End the first run with a stop that fails.
			stopper.failOnce = true
			if err := first.release(); err == nil {
				t.Fatal("release did not report the failed stop")
			}

			// Run the Execution again and launch under a new runtime name.
			second, err := tc.reserve(ctx, admission, key)
			if err != nil {
				t.Fatal(err)
			}
			if len(stopper.stopped) != 2 || stopper.stopped[1].Id != started[0] {
				t.Fatalf("stops before the second launch = %v, want %s twice", stopper.stopped, started[0])
			}
			if err := second.launch(&started); err != nil {
				t.Fatalf("second launch: %v", err)
			}
			if started[0] == started[1] {
				t.Fatalf("both runs launched the runtime %s", started[0])
			}

			// A late second release of the first run leaves the second alone.
			_ = first.release()
			if got := len(stopper.stopped); got != 2 {
				t.Fatalf("stops after the late release = %d, want 2", got)
			}

			// The second run releases its own runtime and all capacity.
			if err := second.release(); err != nil {
				t.Fatal(err)
			}
			capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
			if err != nil {
				t.Fatal(err)
			}
			if capacity.MilliCpuReserved != 0 || stopper.stopped[2].Id != started[1] {
				t.Fatalf("second release stopped %v and left %+v", stopper.stopped, capacity)
			}
		})
	}
}
