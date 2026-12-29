//go:build !tinygo

package forge_worker_runtime

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/sirupsen/logrus"
)

// admissionStopper records durable runtime stops at the Worker boundary.
type admissionStopper struct {
	// stopped records each Docker stop attempt.
	stopped []*forge_runtime.BackendRuntimeIdentity
	// failOnce returns one Docker stop error.
	failOnce bool
	// unconfirmedStops counts unconfirmed stops without an error.
	unconfirmedStops int
	// entered signals that Docker stop has begun.
	entered chan struct{}
	// deniedExecution is the Execution whose runtime this Worker must not stop.
	deniedExecution string
	// release lets a blocked Docker stop confirm.
	release chan struct{}
}

// StopRuntime confirms a stop and records the persisted runtime name.
func (s *admissionStopper) StopRuntime(ctx context.Context, res *forge_runtime.Reservation) (bool, error) {
	// Record the runtime stop and wait on any configured stop gate.
	s.stopped = append(s.stopped, res.GetRuntime())
	if s.entered != nil {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}

	// Return the configured error or unconfirmed runtime stop result.
	if s.deniedExecution != "" && res.GetExecutionObjectKey() == s.deniedExecution {
		return false, errors.Wrap(forge_runtime.ErrStopDenied, "another daemon")
	}
	if s.failOnce {
		s.failOnce = false
		return false, errors.New("Docker stop unconfirmed")
	}
	if s.unconfirmedStops != 0 {
		s.unconfirmedStops--
		return false, nil
	}
	return true, nil
}

// newWorkerAdmissionTestbed opens an offline World with a declared Docker Worker.
func newWorkerAdmissionTestbed(t *testing.T) (*WorkerAdmission, *admissionStopper, world.Engine) {
	// Open the storage testbed for Worker capacity records.
	t.Helper()
	ctx := t.Context()
	btb, err := hydra_testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()), hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(btb.Release)

	// Open the offline World on the storage testbed.
	wtb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wtb.Release)

	// Claim the declared Docker Worker with a recording stopper.
	stopper := &admissionStopper{}
	admission := NewWorkerAdmission(wtb.Engine, "worker/a", wtb.Volume.GetPeerID(), "claim-1", stopper)
	if err := admission.ApplyDeclaration(ctx, "devices/self", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{"docker"},
	}); err != nil {
		t.Fatal(err)
	}
	return admission, stopper, wtb.Engine
}

// reserveDocker creates a real Execution for the admission boundary to inspect.
func reserveDocker(t *testing.T, admission *WorkerAdmission, ctx context.Context, key string, conf *forge_lib_docker.Config) (forge_lib_docker.Reservation, error) {
	// Create the Execution that the Worker reservation will inspect.
	t.Helper()
	ws := world.NewEngineWorldState(admission.engine, true)
	_, err := forge_execution.CreateExecutionWithTarget(ctx, ws, admission.peerID, key, admission.peerID,
		forge_target.NewValueSet(), &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}, nil, timestamp.Now())
	if err != nil {
		t.Fatal(err)
	}
	return admission.Reserve(ctx, key, conf, noWaiting)
}

// noWaiting accepts a Reserve's wait reports.
func noWaiting(context.Context, *forge_target.Waiting) error { return nil }

// TestWorkerAdmissionRejectsOtherWorkerPlacement keeps backend creation behind
// the selected Worker's capacity claim even if a resolver picks this factory.
func TestWorkerAdmissionRejectsOtherWorkerPlacement(t *testing.T) {
	// Create a Worker admission and Execution assigned to another Worker.
	admission, _, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	const key = "exec/other-worker"
	ws := world.NewEngineWorldState(admission.engine, true)
	object, _, err := world.CreateWorldObject(ctx, ws, key, func(cursor *block.Cursor) error {
		cursor.SetBlock(&forge_execution.Execution{
			ExecutionState: forge_execution.State_ExecutionState_PENDING,
			PeerId:         admission.peerID.String(),
			Placement:      &forge_worker.Placement{WorkerObjectKey: "worker/b", PeerId: admission.peerID.String()},
			Timestamp:      timestamp.Now(),
		}, true)
		return nil
	})
	world.ReleaseObjectState(object)
	if err != nil {
		t.Fatal(err)
	}

	// Verify the Worker refuses capacity for another Worker placement.
	if _, err := admission.Reserve(ctx, key, &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20}, noWaiting); err == nil {
		t.Fatal("backend capacity was reserved on another Worker")
	}
}

// TestWorkerAdmissionReleaseStopsAndCredits proves one active runtime stops
// before its debit is credited, and a repeated release has no extra effect.
func TestWorkerAdmissionReleaseStopsAndCredits(t *testing.T) {
	// Reserve Docker capacity in an offline Worker World.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	grant, err := reserveDocker(t, admission, ctx, "exec/one", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}

	// Read the durable reservation request.
	reserved, err := admission.admission.LookupReservation(ctx, forge_runtime.BuildReservationObjectKey("exec/one"))
	if err != nil {
		t.Fatal(err)
	}

	// Verify the requested Docker resources reached the reservation.
	if reserved.Request.MilliCpu != 500 || reserved.Request.MemoryBytes != 1<<20 || reserved.Request.Backend != "docker" {
		t.Fatalf("Docker request did not reach Reserve: %+v", reserved.Request)
	}

	// Launch the runtime and read its debited Worker capacity.
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	before, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify the active runtime holds its capacity debit.
	if before.MilliCpuReserved != 500 || before.MemoryBytesReserved != 1<<20 {
		t.Fatalf("reservation debit missing: %+v", before)
	}

	// Release the runtime twice to exercise terminal cleanup.
	if err := grant.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if err := grant.Release(ctx); err != nil {
		t.Fatal(err)
	}

	// Read the Worker capacity after runtime cleanup.
	after, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify cleanup credits capacity and stops the runtime exactly once.
	if after.MilliCpuReserved != 0 || after.MemoryBytesReserved != 0 {
		t.Fatalf("reservation debit retained: %+v", after)
	}
	if len(stopper.stopped) != 1 || stopper.stopped[0].Id == "" {
		t.Fatalf("runtime stop count = %+v", stopper.stopped)
	}
}

// TestWorkerAdmissionDeclarationRemovalDrainsRunningRuntime proves declaration removal
// stops a persisted runtime and deletes the drained capacity record.
func TestWorkerAdmissionDeclarationRemovalDrainsRunningRuntime(t *testing.T) {
	// Reserve and launch a runtime on the declared Docker Worker.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	grant, err := reserveDocker(t, admission, ctx, "exec/drain", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// Remove the Worker declaration to drain the runtime.
	if err := admission.ApplyDeclaration(ctx, "devices/self", nil); err != nil {
		t.Fatal(err)
	}

	// Verify declaration removal stopped the runtime and removed capacity.
	if len(stopper.stopped) != 1 {
		t.Fatalf("declaration drain stopped %d runtimes, want 1", len(stopper.stopped))
	}
	if _, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a"); !errors.Is(err, forge_runtime.ErrWorkerNotObserved) {
		t.Fatalf("drained capacity retained: %v", err)
	}

	// Verify releasing the drained reservation completes.
	if err := grant.Release(ctx); err != nil {
		t.Fatalf("terminal release: %v", err)
	}
}

// TestWorkerAdmissionPendingStopRetainsClaim proves a failed Docker stop keeps
// the debit and owner until a lease renewal confirms stop and completes drain.
func TestWorkerAdmissionPendingStopRetainsClaim(t *testing.T) {
	// Reserve and launch a runtime with a bounded test context.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	grant, err := reserveDocker(t, admission, ctx, "exec/pending", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// Remove declaration while the Docker stop reports an error.
	stopper.failOnce = true
	if err := admission.ApplyDeclaration(ctx, "devices/self", nil); !errors.Is(err, ErrWorkerStopPending) {
		t.Fatalf("unconfirmed declaration drain = %v, want pending stop", err)
	}

	// Read the capacity retained by the unconfirmed stop.
	capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify the pending stop retains its claim and capacity debit.
	if capacity.MilliCpuReserved != 500 || capacity.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_DRAINING || admission.epoch == 0 {
		t.Fatalf("unconfirmed stop lost owner or debit: %+v", capacity)
	}

	// Read the reservation awaiting runtime stop confirmation.
	key := forge_runtime.BuildReservationObjectKey("exec/pending")
	res, err := admission.admission.LookupReservation(ctx, key)
	if err != nil {
		t.Fatal(err)
	}

	// Verify the unconfirmed reservation remains debited.
	if res.State != forge_runtime.ReservationState_RESERVATION_STATE_PENDING_STOP || res.GetCleanup().GetCapacityReleased() {
		t.Fatalf("unconfirmed stop was credited: %+v", res)
	}

	// Renew the claim to reconcile the pending runtime stop.
	if err := admission.Renew(ctx); err != nil {
		t.Fatalf("pending stop renewal = %v", err)
	}

	// Read the reservation after stop reconciliation.
	res, err = admission.admission.LookupReservation(ctx, key)
	if err != nil {
		t.Fatal(err)
	}

	// Verify the confirmed stop credits capacity and removes the drained Worker.
	if !res.State.Terminal() || !res.Cleanup.RuntimeStopped || !res.Cleanup.CapacityReleased {
		t.Fatalf("confirmed stop did not credit: %+v", res)
	}
	if _, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a"); !errors.Is(err, forge_runtime.ErrWorkerNotObserved) {
		t.Fatalf("drained capacity retained: %v", err)
	}

	// Verify renewal after drain completes without another runtime stop.
	if err := admission.Renew(ctx); err != nil {
		t.Fatalf("renew after drain = %v", err)
	}
	if len(stopper.stopped) != 2 {
		t.Fatalf("runtime stop attempts = %d, want 2", len(stopper.stopped))
	}
}

// TestWorkerAdmissionDeniedStopHoldsOnlyItsCapacity restarts a Worker that must
// not stop one of its earlier runtimes. The Worker stops the others and admits
// work on all but that runtime's capacity.
func TestWorkerAdmissionDeniedStopHoldsOnlyItsCapacity(t *testing.T) {
	// Launch four runtimes, then leave them as a crashed execution does.
	first, stopper, eng := newWorkerAdmissionTestbed(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, key := range []string{"exec/a", "exec/b", "exec/denied", "exec/c"} {
		grant, err := reserveDocker(t, first, ctx, key, &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}

	// Restart the Worker. It reports the denied stop with its reason.
	stopper.deniedExecution = "exec/denied"
	restarted := NewWorkerAdmission(eng, "worker/a", first.peerID, "claim-2", stopper)
	declaration := &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{"docker"},
	}
	err := restarted.ApplyDeclaration(ctx, "devices/self", declaration)
	if !errors.Is(err, ErrWorkerStopDenied) || !strings.Contains(err.Error(), "another daemon") {
		t.Fatalf("restart = %v, want ErrWorkerStopDenied with its reason", err)
	}

	// Only the denied runtime keeps its reservation and its capacity.
	for key, want := range map[string]forge_runtime.ReservationState{
		"exec/a":      forge_runtime.ReservationState_RESERVATION_STATE_RELEASED,
		"exec/b":      forge_runtime.ReservationState_RESERVATION_STATE_RELEASED,
		"exec/c":      forge_runtime.ReservationState_RESERVATION_STATE_RELEASED,
		"exec/denied": forge_runtime.ReservationState_RESERVATION_STATE_PENDING_STOP,
	} {
		res, err := restarted.admission.LookupReservation(ctx, forge_runtime.BuildReservationObjectKey(key))
		if err != nil {
			t.Fatal(err)
		}
		if res.State != want {
			t.Errorf("%s: state = %s, want %s", key, res.State, want)
		}
	}
	capacity, err := restarted.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}
	if capacity.MilliCpuReserved != 500 || capacity.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE {
		t.Fatalf("denied stop left capacity %+v, want 500 reserved and active", capacity)
	}

	// The Worker runs work that fits in the rest, and keeps its claim.
	if _, err := reserveDocker(t, restarted, ctx, "exec/new", &forge_lib_docker.Config{Image: "img", MilliCpu: 1500, MemoryBytes: 1 << 20}); err != nil {
		t.Fatalf("reserve the capacity left: %v", err)
	}
	if err := restarted.Renew(ctx); err != nil {
		t.Fatal(err)
	}

	// Removing the declaration stays pending while the denied runtime remains.
	if err := restarted.ApplyDeclaration(ctx, "devices/self", nil); !errors.Is(err, ErrWorkerStopPending) {
		t.Fatalf("drain = %v, want pending stop", err)
	}
	stopper.deniedExecution = ""
	if err := restarted.Renew(ctx); err != nil {
		t.Fatalf("drain once the stop is allowed: %v", err)
	}
}

// TestWorkerAdmissionUnconfirmedStopRetainsClaim covers a stopper that reports
// no error but cannot yet confirm that Docker stopped the runtime.
func TestWorkerAdmissionUnconfirmedStopRetainsClaim(t *testing.T) {
	// Reserve and launch a runtime with a bounded test context.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	grant, err := reserveDocker(t, admission, ctx, "exec/unconfirmed", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// Remove Worker declaration while runtime stop remains unconfirmed.
	stopper.unconfirmedStops = 2
	if err := admission.ApplyDeclaration(ctx, "devices/self", nil); !errors.Is(err, ErrWorkerStopPending) {
		t.Fatalf("unconfirmed declaration drain = %v", err)
	}

	// Renew the Worker claim to finish the pending stop.
	if err := admission.Renew(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify confirmed stop removes Worker capacity after three attempts.
	if _, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a"); !errors.Is(err, forge_runtime.ErrWorkerNotObserved) {
		t.Fatalf("drained capacity retained: %v", err)
	}
	if len(stopper.stopped) != 3 {
		t.Fatalf("runtime stop attempts = %d, want 3", len(stopper.stopped))
	}
}

// TestWorkerAdmissionDeclarationReductionStopsAndCredits proves a smaller envelope
// stops an active Docker runtime before reopening admission.
func TestWorkerAdmissionDeclarationReductionStopsAndCredits(t *testing.T) {
	// Reserve and launch a runtime under the original Worker capacity.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	grant, err := reserveDocker(t, admission, ctx, "exec/reduced", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// Reduce the declared Worker capacity below the active reservation.
	if err := admission.ApplyDeclaration(ctx, "devices/self", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 200, MemoryBytes: 1 << 20, Backends: []string{"docker"},
	}); err != nil {
		t.Fatal(err)
	}

	// Read the Worker capacity after declaration reduction.
	capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify the smaller declaration stopped the runtime and reopened admission.
	if capacity.MilliCpuReserved != 0 || capacity.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE {
		t.Fatalf("lowered declaration retained debit or drain: %+v", capacity)
	}
	if len(stopper.stopped) != 1 {
		t.Fatalf("lowered declaration stopped %d runtimes, want 1", len(stopper.stopped))
	}

	// Verify renewal and release complete after declaration reduction.
	if err := admission.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	if err := grant.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestWorkerAdmissionBackendRemovalStopsAndCredits proves a fitting envelope
// cannot preserve Docker custody after removing its backend capability.
func TestWorkerAdmissionBackendRemovalStopsAndCredits(t *testing.T) {
	// Reserve and launch a Docker runtime under the original declaration.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	grant, err := reserveDocker(t, admission, ctx, "exec/backend-removal", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// Replace Docker with the native Worker backend.
	if err := admission.ApplyDeclaration(ctx, "devices/self", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{"native"},
	}); err != nil {
		t.Fatal(err)
	}

	// Read the capacity after removing the Docker backend.
	capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify backend removal stops Docker and rejects new Docker reservations.
	if capacity.MilliCpuReserved != 0 || capacity.MemoryBytesReserved != 0 || capacity.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE {
		t.Fatalf("backend removal retained Docker debit: %+v", capacity)
	}
	if len(stopper.stopped) != 1 {
		t.Fatalf("backend removal stopped %d runtimes, want 1", len(stopper.stopped))
	}
	if _, err := reserveDocker(t, admission, ctx, "exec/rejected", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20}); !errors.Is(err, forge_runtime.ErrBackendUnsupported) {
		t.Fatalf("Docker reservation after backend removal = %v", err)
	}

	// Release the terminal Docker reservation.
	if err := grant.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestWorkerAdmissionBackendRemovalWaitsForStop keeps the Worker draining
// when Docker cannot yet confirm its stop under a fitting new envelope.
func TestWorkerAdmissionBackendRemovalWaitsForStop(t *testing.T) {
	// Reserve and launch a Docker runtime before changing backends.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	grant, err := reserveDocker(t, admission, ctx, "exec/backend-pending", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// Remove Docker while runtime stop remains unconfirmed.
	stopper.unconfirmedStops = 2
	declaration := &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{"native"},
	}
	if err := admission.ApplyDeclaration(ctx, "devices/self", declaration); !errors.Is(err, ErrWorkerStopPending) {
		t.Fatalf("unconfirmed Docker stop = %v, want pending", err)
	}

	// Read the Worker capacity while Docker stop is pending.
	capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify the unconfirmed stop keeps admission draining and debited.
	if capacity.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_DRAINING || capacity.MilliCpuReserved != 500 {
		t.Fatalf("unconfirmed stop reopened admission: %+v", capacity)
	}

	// Renew the Worker claim to reconcile pending Docker cleanup.
	if err := admission.Renew(ctx); err != nil {
		t.Fatal(err)
	}

	// Read Worker capacity after runtime stop confirmation.
	capacity, err = admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify confirmed cleanup reopens capacity without the Docker debit.
	if capacity.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE || capacity.MilliCpuReserved != 0 {
		t.Fatalf("confirmed stop did not reopen declaration: %+v", capacity)
	}

	// Release the terminal Docker reservation.
	if err := grant.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestWorkerAdmissionBlockedLaunchRenewsAndDrains proves renewal can run while
// Docker create is blocked and declaration removal cannot leave a late container.
func TestWorkerAdmissionBlockedLaunchRenewsAndDrains(t *testing.T) {
	// Reserve the active and late Docker launches with a bounded context.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	grant, err := reserveDocker(t, admission, ctx, "exec/blocked", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	late, err := reserveDocker(t, admission, ctx, "exec/late", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}

	// Start Docker creation behind a controlled callback gate.
	created := make(chan struct{})
	continueCreate := make(chan struct{})
	launchDone := make(chan error, 1)
	go func() {
		launchDone <- grant.Launch(ctx, func(string) error {
			close(created)
			<-continueCreate
			return nil
		})
	}()
	select {
	case <-created:
	case <-time.After(5 * time.Second):
		t.Fatal("Docker create did not block")
	}

	// Advance the admission clock past the original owner deadline and prove
	// the live launch can extend both claim and reservation custody.
	var now atomic.Int64
	base := time.Now().UTC()
	now.Store(base.Add(40 * time.Second).UnixNano())
	admission.admission.SetTimeNow(func() time.Time { return time.Unix(0, now.Load()).UTC() })
	if err := admission.Renew(ctx); err != nil {
		t.Fatal(err)
	}

	// Advance the controlled clock and read the renewed Worker claim.
	now.Store(base.Add(65 * time.Second).UnixNano())
	capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify the Worker claim survives beyond its original deadline.
	if !time.Unix(0, now.Load()).Before(capacity.OwnerLeaseExpiresAt.AsTime()) {
		t.Fatalf("owner claim expired during create: %v", capacity.OwnerLeaseExpiresAt.AsTime())
	}

	// Read the runtime reservation after claim renewal.
	res, err := admission.admission.LookupReservation(ctx, forge_runtime.BuildReservationObjectKey("exec/blocked"))
	if err != nil {
		t.Fatal(err)
	}

	// Verify the runtime reservation lease also advanced.
	if !time.Unix(0, now.Load()).Before(res.LeaseExpiresAt.AsTime()) {
		t.Fatalf("reservation expired during create: %v", res.LeaseExpiresAt.AsTime())
	}
	if !res.LeaseExpiresAt.AsTime().After(base.Add(forge_runtime.DefaultLeaseDuration)) {
		t.Fatalf("reservation lease was not renewed during create: %v", res.LeaseExpiresAt.AsTime())
	}

	// Remove declaration while create is blocked. Drain must wait for the callback
	// and then stop its named runtime before releasing the capacity record.
	drainDone := make(chan error, 1)
	drainEntered := make(chan struct{})
	admission.mtx.Lock()
	fenced := admission.changed
	admission.mtx.Unlock()
	go func() {
		close(drainEntered)
		drainDone <- admission.ApplyDeclaration(ctx, "devices/self", nil)
	}()
	<-drainEntered

	// Wait for declaration removal to fence Worker admission.
	select {
	case <-fenced:
	case <-ctx.Done():
		t.Fatal("declaration removal did not fence admission")
	}

	// Verify declaration drain remains blocked on Docker creation.
	select {
	case err := <-drainDone:
		t.Fatalf("declaration drain passed blocked create: %v", err)
	default:
	}

	// Inspect Worker admission while declaration drain is pending.
	admission.mtx.Lock()
	active := admission.active
	admission.mtx.Unlock()

	// Verify the pending declaration drain fenced new reservations.
	if active {
		t.Fatal("declaration removal did not fence admission during blocked create")
	}

	// Renew the pending drain while Docker creation remains blocked.
	now.Store(base.Add(90 * time.Second).UnixNano())
	if err := admission.Renew(ctx); err != nil {
		t.Fatalf("renew during pending drain: %v", err)
	}

	// Release Docker creation and wait for launch and drain completion.
	close(continueCreate)
	if err := <-launchDone; err != nil {
		t.Fatal(err)
	}
	if err := <-drainDone; err != nil {
		t.Fatal(err)
	}

	// Verify drain stopped the runtime and rejects a late launch.
	if len(stopper.stopped) != 1 {
		t.Fatalf("drain stopped %d runtimes, want 1", len(stopper.stopped))
	}
	started := false
	if err := late.Launch(ctx, func(string) error { started = true; return nil }); !errors.Is(err, forge_runtime.ErrCapacityDraining) {
		t.Fatalf("late launch error = %v, want draining", err)
	}
	if started {
		t.Fatal("late Docker runtime started after drain")
	}
}

// startStalledRenewal leaves the Worker draining behind an unconfirmed stop, and
// starts a renewal that retries the stop, which stalls until stopper.release
// closes. The returned channel receives the renewal's result.
func startStalledRenewal(t *testing.T, ctx context.Context, admission *WorkerAdmission, stopper *admissionStopper, key string) <-chan error {
	// Leave the stop unconfirmed for the declaration and its retry.
	t.Helper()
	startStalledStop(t, ctx, admission, stopper, key)
	entered, release := stopper.entered, stopper.release
	stopper.entered, stopper.unconfirmedStops = nil, 2
	declaration := &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{"native"},
	}
	if err := admission.ApplyDeclaration(ctx, "devices/self", declaration); !errors.Is(err, ErrWorkerStopPending) {
		t.Fatalf("unconfirmed stop = %v, want pending", err)
	}

	// Stall the stop the renewal retries.
	stopper.entered, stopper.release, stopper.unconfirmedStops = entered, release, 0
	renewed := make(chan error, 1)
	go func() { renewed <- admission.Renew(ctx) }()
	return renewed
}

// startStalledStop launches a runtime whose stop stalls until stopper.release
// closes, and returns its reservation.
func startStalledStop(t *testing.T, ctx context.Context, admission *WorkerAdmission, stopper *admissionStopper, key string) forge_lib_docker.Reservation {
	t.Helper()
	grant, err := reserveDocker(t, admission, ctx, key, &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	stopper.entered = make(chan struct{})
	stopper.release = make(chan struct{})
	return grant
}

// renewDuringStop requires a renewal to finish while a runtime stop is stalled,
// then lets the stop finish.
func renewDuringStop(t *testing.T, ctx context.Context, admission *WorkerAdmission, stopper *admissionStopper) {
	t.Helper()
	<-stopper.entered
	defer close(stopper.release)
	renewed := make(chan error, 1)
	go func() { renewed <- admission.Renew(ctx) }()
	select {
	case err := <-renewed:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("a runtime stop blocked claim renewal")
	}
}

// TestWorkerAdmissionReleaseRenewsDuringStop proves the Worker keeps its claim
// while a released runtime takes long to stop.
func TestWorkerAdmissionReleaseRenewsDuringStop(t *testing.T) {
	// Release a runtime whose stop stalls, and renew the claim meanwhile.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	grant := startStalledStop(t, ctx, admission, stopper, "exec/slow-stop")
	released := make(chan error, 1)
	go func() { released <- grant.Release(ctx) }()
	renewDuringStop(t, ctx, admission, stopper)

	// The confirmed stop credits the capacity.
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}
	if capacity.MilliCpuReserved != 0 || capacity.MemoryBytesReserved != 0 {
		t.Fatalf("reservation debit retained: %+v", capacity)
	}
}

// TestWorkerAdmissionDrainRenewsDuringStop proves a renewal that finishes a
// pending drain does not block the next renewal while a runtime stops.
func TestWorkerAdmissionDrainRenewsDuringStop(t *testing.T) {
	// Stall a renewal that finishes a drain, and renew again meanwhile.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	finishing := startStalledRenewal(t, ctx, admission, stopper, "exec/slow-drain")
	renewDuringStop(t, ctx, admission, stopper)

	// The confirmed stop reopens the declared capacity.
	if err := <-finishing; err != nil {
		t.Fatal(err)
	}
	capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}
	if capacity.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE || capacity.MilliCpuReserved != 0 {
		t.Fatalf("confirmed stop did not reopen the Worker: %+v", capacity)
	}
}

// TestWorkerAdmissionStaysFencedAfterRenewal proves a renewal that was stopping
// a runtime does not leave admission open behind a drain that waited for it.
func TestWorkerAdmissionStaysFencedAfterRenewal(t *testing.T) {
	for name, drain := range map[string]func(*WorkerAdmission, context.Context) error{
		"close": (*WorkerAdmission).Close,
		"undeclare": func(w *WorkerAdmission, ctx context.Context) error {
			return w.ApplyDeclaration(ctx, "devices/self", nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Start the drain while a renewal stops a runtime, and give it time
			// to queue behind the renewal.
			admission, stopper, _ := newWorkerAdmissionTestbed(t)
			ctx := t.Context()
			renewed := startStalledRenewal(t, ctx, admission, stopper, "exec/fenced")
			<-stopper.entered
			drained := make(chan error, 1)
			go func() { drained <- drain(admission, ctx) }()
			time.Sleep(200 * time.Millisecond)
			close(stopper.release)

			// The renewal reopens the Worker before the drain closes it.
			if err := <-renewed; err != nil {
				t.Fatal(err)
			}
			if err := <-drained; err != nil {
				t.Fatal(err)
			}
			admission.mtx.Lock()
			defer admission.mtx.Unlock()
			if admission.active {
				t.Fatal("a drained Worker still admits work")
			}
		})
	}
}

// TestWorkerAdmissionLaunchFailureStopsNamedRuntime proves create or start
// failure leaves the preactivated Docker name under cleanup custody.
func TestWorkerAdmissionLaunchFailureStopsNamedRuntime(t *testing.T) {
	for _, stage := range []string{"create", "start"} {
		t.Run(stage, func(t *testing.T) {
			// Reserve Docker capacity for the failing launch stage.
			admission, stopper, _ := newWorkerAdmissionTestbed(t)
			ctx := t.Context()
			grant, err := reserveDocker(t, admission, ctx, "exec/failed", &forge_lib_docker.Config{
				Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20,
			})
			if err != nil {
				t.Fatal(err)
			}

			// Fail the runtime launch after capturing its durable name.
			var name string
			launchErr := errors.New(stage + " failed")
			if err := grant.Launch(ctx, func(runtimeName string) error {
				name = runtimeName
				return launchErr
			}); !errors.Is(err, launchErr) {
				t.Fatalf("Launch error = %v, want %v", err, launchErr)
			}

			// Release the failed launch to stop the named runtime.
			if err := grant.Release(ctx); err != nil {
				t.Fatal(err)
			}

			// Verify cleanup stops the exact runtime name once.
			if len(stopper.stopped) != 1 || stopper.stopped[0].Id != name || name == "" {
				t.Fatalf("named runtime cleanup = %+v, want %q", stopper.stopped, name)
			}

			// Read Worker capacity after failed runtime cleanup.
			capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
			if err != nil {
				t.Fatal(err)
			}

			// Verify the failed launch retains no capacity debit.
			if capacity.MilliCpuReserved != 0 || capacity.MemoryBytesReserved != 0 {
				t.Fatalf("failed launch retained debit: %+v", capacity)
			}
		})
	}
}

// TestWorkerAdmissionRenewExtendsActiveReservation keeps a long running
// Docker target from losing its lease while its Worker remains alive.
func TestWorkerAdmissionRenewExtendsActiveReservation(t *testing.T) {
	// Reserve Docker capacity for a long-running execution.
	admission, _, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	grant, err := reserveDocker(t, admission, ctx, "exec/long", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}

	// Advance the controlled clock and renew the Worker claim.
	now := time.Now().UTC().Add(30 * time.Second)
	admission.admission.SetTimeNow(func() time.Time { return now })
	if err := admission.Renew(ctx); err != nil {
		t.Fatal(err)
	}

	// Read the active reservation after lease renewal.
	res, err := admission.admission.LookupReservation(ctx, forge_runtime.BuildReservationObjectKey("exec/long"))
	if err != nil {
		t.Fatal(err)
	}

	// Verify renewal extends the runtime lease.
	if res.LeaseExpiresAt.AsTime().Before(now.Add(forge_runtime.DefaultLeaseDuration)) {
		t.Fatalf("reservation lease did not advance: %v", res.LeaseExpiresAt.AsTime())
	}

	// Release the renewed runtime reservation.
	if err := grant.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestWorkerAdmissionReclaimStopsPreviousRuntime proves a restarted Worker
// reclaims the Device claim and stops old custody before admitting new work.
func TestWorkerAdmissionReclaimStopsPreviousRuntime(t *testing.T) {
	// Reserve and launch a runtime under the original Worker claim.
	admission, stopper, eng := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	grant, err := reserveDocker(t, admission, ctx, "exec/old", &forge_lib_docker.Config{Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// Reclaim the Worker capacity with a replacement execution.
	replacement := NewWorkerAdmission(eng, "worker/a", admission.peerID, "claim-2", stopper)
	if err := replacement.ApplyDeclaration(ctx, "devices/self", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{"docker"},
	}); err != nil {
		t.Fatal(err)
	}

	// Verify reclaim stops the previous runtime once.
	if len(stopper.stopped) != 1 {
		t.Fatalf("reclaim stopped %d runtimes, want 1", len(stopper.stopped))
	}

	// Read the replacement Worker capacity claim.
	capacity, err := replacement.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}

	// Verify reclaim advances the epoch and clears the stale debit.
	if capacity.MilliCpuReserved != 0 || capacity.OwnerEpoch <= 1 {
		t.Fatalf("reclaim retained stale debit or epoch: %+v", capacity)
	}

	// Verify late release of the previous reservation completes.
	if err := grant.Release(ctx); err != nil {
		t.Fatalf("late terminal release: %v", err)
	}
}

// TestWorkerAdmissionCardWaits proves a busy card makes Reserve wait until the
// holder's credit, reporting the wait and clearing it once granted, a request
// the Worker could never hold fails at once, and each grant carries its card's
// device nodes.
func TestWorkerAdmissionCardWaits(t *testing.T) {
	// Declare a Worker with one AMD card.
	admission, _, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	card := &s4wave_device.GraphicsCard{
		Id:          "0000:03:00.0",
		Vendor:      s4wave_device.GraphicsCardVendor_GRAPHICS_CARD_VENDOR_AMD,
		MemoryBytes: 12 << 30,
		DevicePaths: []string{"/dev/kfd", "/dev/dri/renderD128"},
	}
	if err := admission.ApplyDeclaration(ctx, "devices/self", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{"docker"},
		Cards: []*s4wave_device.GraphicsCard{card},
	}); err != nil {
		t.Fatal(err)
	}
	conf := func(count uint32) *forge_lib_docker.Config {
		return &forge_lib_docker.Config{
			Image: "img", MilliCpu: 500, MemoryBytes: 1 << 20,
			Cards: &s4wave_device.GraphicsCardRequest{Count: count},
		}
	}

	// The first Execution takes the card and its device nodes.
	first, err := reserveDocker(t, admission, ctx, "exec/first", conf(1))
	if err != nil {
		t.Fatal(err)
	}
	if got := first.Devices(); len(got) != 2 || got[0] != "/dev/kfd" || got[1] != "/dev/dri/renderD128" {
		t.Fatalf("first grant devices %v", got)
	}

	// Two cards on a one-card Worker fail at once.
	if _, err := reserveDocker(t, admission, ctx, "exec/two", conf(2)); !errors.Is(err, forge_runtime.ErrCapacityNeverFits) {
		t.Fatalf("two-card request: %v", err)
	}

	// The second Execution waits while the first holds the card.
	type result struct {
		grant forge_lib_docker.Reservation
		err   error
	}
	second := make(chan result, 1)
	ws := world.NewEngineWorldState(admission.engine, true)
	if _, err := forge_execution.CreateExecutionWithTarget(ctx, ws, admission.peerID, "exec/second", admission.peerID,
		forge_target.NewValueSet(), &forge_target.Target{Exec: &forge_target.Exec{Disable: true}}, nil, timestamp.Now()); err != nil {
		t.Fatal(err)
	}
	reports := make(chan *forge_target.Waiting, 4)
	report := func(_ context.Context, waiting *forge_target.Waiting) error {
		reports <- waiting
		return nil
	}
	go func() {
		grant, err := admission.Reserve(ctx, "exec/second", conf(1), report)
		second <- result{grant, err}
	}()
	select {
	case r := <-second:
		t.Fatalf("second reservation did not wait: %v", r.err)
	case waiting := <-reports:
		if got := waiting.GetCapacity().Describe(); got != "a graphics card on worker/a" {
			t.Fatalf("second reports waiting for %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second reservation reported no wait")
	}

	// The first Execution's release wakes the second with the card.
	if err := first.Launch(ctx, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := first.Release(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-second:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if len(r.grant.Devices()) != 2 {
			t.Fatalf("second grant devices %v", r.grant.Devices())
		}
		if len(reports) != 1 || (<-reports) != nil {
			t.Fatal("second reservation did not clear its wait once")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second reservation did not wake after the release")
	}
}

// TestWorkerAdmissionSandboxConsentAndRemovedBackendDrain verifies that
// WorkerAdmission.CheckConsent rejects unapproved sandbox backends with
// ErrPolicyDenied and that removing bwrap from the declaration drains active
// bwrap custody before reopening admission.
func TestWorkerAdmissionSandboxConsentAndRemovedBackendDrain(t *testing.T) {
	// Observe a Worker declaring only bwrap and verify declaration consent.
	admission, stopper, _ := newWorkerAdmissionTestbed(t)
	ctx := t.Context()
	if err := admission.ApplyDeclaration(ctx, "devices/self", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{forge_sandbox.BackendBwrap},
	}); err != nil {
		t.Fatal(err)
	}
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		Entrypoint:     []string{"/bin/true"},
		MilliCpu:       500,
		MemoryBytes:    1 << 20,
	}
	if err := admission.CheckConsent(ctx, "", forge_sandbox.BackendBwrap, spec); err != nil {
		t.Fatalf("expected consent for declared bwrap backend, got %v", err)
	}
	if err := admission.CheckConsent(ctx, "", forge_sandbox.BackendS4fsNs, spec); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied for undeclared s4fs-ns backend, got %v", err)
	}

	// The Worker's gate also needs the operator to grant the host root this
	// spec runs on.
	gate := &workerConsentGate{}
	gate.bind(admission)
	if err := gate.CheckConsent(ctx, "", forge_sandbox.BackendBwrap, spec); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied for the ungranted host root, got %v", err)
	}
	gate.host = &forge_hostaccess.Policy{ReadPaths: []string{"/"}}
	if err := gate.CheckConsent(ctx, "", forge_sandbox.BackendBwrap, spec); err != nil {
		t.Fatalf("expected consent for the granted host root, got %v", err)
	}

	// Reserve and launch a bwrap runtime through SandboxAdmission.
	grant, err := admission.SandboxAdmission().Reserve(ctx, "exec/bwrap-drain", forge_sandbox.BackendBwrap, spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = grant.Launch(ctx, func(runtimeID string) (*forge_runtime.BackendRuntimeIdentity, error) {
		return &forge_runtime.BackendRuntimeIdentity{Backend: forge_sandbox.BackendBwrap, Id: runtimeID}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Remove bwrap from the declaration (leaving docker) and confirm the
	// bwrap reservation is drained and stopped before reopening admission.
	if err := admission.ApplyDeclaration(ctx, "devices/self", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/a", MilliCpu: 2000, MemoryBytes: 2 << 30, Backends: []string{forge_sandbox.BackendDocker},
	}); err != nil {
		t.Fatal(err)
	}
	capacity, err := admission.admission.LookupWorkerCapacityAdmission(ctx, "worker/a")
	if err != nil {
		t.Fatal(err)
	}
	if capacity.MilliCpuReserved != 0 || capacity.MemoryBytesReserved != 0 {
		t.Fatalf("removing bwrap retained debit: %+v", capacity)
	}
	if len(stopper.stopped) != 1 || stopper.stopped[0].GetBackend() != forge_sandbox.BackendBwrap {
		t.Fatalf("expected 1 stopped bwrap runtime, got %+v", stopper.stopped)
	}
	if err := admission.CheckConsent(ctx, "", forge_sandbox.BackendBwrap, spec); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied after bwrap removal, got %v", err)
	}
}

// stubPluginBuildSandboxRuntime is a minimal SandboxRuntime for testing
// WorkerAdmission sandboxed plugin-build capability advertisement.
type stubPluginBuildSandboxRuntime struct {
	// caps reports the backend identity, floor, and network modes.
	caps *forge_sandbox.BackendCapabilities
	// hostErr controls CheckHost readiness.
	hostErr error
}

// Capabilities returns the configured BackendCapabilities.
func (s *stubPluginBuildSandboxRuntime) Capabilities(context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return s.caps, nil
}

// CheckHost returns hostErr.
func (s *stubPluginBuildSandboxRuntime) CheckHost(context.Context, *forge_sandbox.SandboxSpec) error {
	return s.hostErr
}

// Start is unused in capability advertisement tests.
func (s *stubPluginBuildSandboxRuntime) Start(context.Context, *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Stop is unused in capability advertisement tests.
func (s *stubPluginBuildSandboxRuntime) Stop(context.Context, string) (*forge_runtime.CleanupReceipt, error) {
	return &forge_runtime.CleanupReceipt{RuntimeStopped: true}, nil
}

// Attach is unused in capability advertisement tests.
func (s *stubPluginBuildSandboxRuntime) Attach(context.Context, string, *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unused in capability advertisement tests.
func (s *stubPluginBuildSandboxRuntime) Snapshot(context.Context, string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unused in capability advertisement tests.
func (s *stubPluginBuildSandboxRuntime) Restore(context.Context, *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports no running sandbox instances.
func (s *stubPluginBuildSandboxRuntime) Reconcile(context.Context, *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// TestWorkerAdmissionAdvertisesPluginBuildSandboxCapability verifies that a
// Worker running an active s4fs-ns or kvm-qemu sandbox runtime advertises
// CapabilityPluginBuildSandbox in WorkerCapacity.Backends, whereas a Worker
// with no active sandbox runtime (such as macOS or docker-only) does not.
func TestWorkerAdmissionAdvertisesPluginBuildSandboxCapability(t *testing.T) {
	// Create a World testbed and a WorkerAdmission with an active s4fs-ns registry.
	ctx := t.Context()
	wtb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()
	stopper := &admissionStopper{}
	readyS4fs := &stubPluginBuildSandboxRuntime{
		caps: &forge_sandbox.BackendCapabilities{
			BackendId:      forge_sandbox.BackendS4fsNs,
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			SupportedNetworkModes: []forge_sandbox.NetworkMode{
				forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
				forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			},
		},
	}
	readyReg, err := forge_sandbox.NewRegistry(ctx, readyS4fs)
	if err != nil {
		t.Fatal(err)
	}

	// Applying a declaration with s4fs-ns advertises CapabilityPluginBuildSandbox.
	admission := NewWorkerAdmission(wtb.Engine, "worker/linux-sbx", wtb.Volume.GetPeerID(), "claim-sbx", stopper)
	admission.SetSandboxRegistry(readyReg)
	decl := &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/linux-sbx",
		MilliCpu:        4000,
		MemoryBytes:     4 << 30,
		Backends:        []string{forge_sandbox.BackendDocker, forge_sandbox.BackendS4fsNs},
	}
	if err := admission.ApplyDeclaration(ctx, "devices/linux", decl); err != nil {
		t.Fatal(err)
	}
	cap, err := forge_runtime.LookupWorkerCapacity(ctx, wtb.WorldState, "worker/linux-sbx")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cap.GetBackends(), forge_sandbox.CapabilityPluginBuildSandbox) {
		t.Fatalf("linux sandbox worker backends = %v, want %q", cap.GetBackends(), forge_sandbox.CapabilityPluginBuildSandbox)
	}

	// Re-applying the identical declaration keeps admission active without false drain.
	if err := admission.ApplyDeclaration(ctx, "devices/linux", decl); err != nil {
		t.Fatal(err)
	}
	cap, err = forge_runtime.LookupWorkerCapacity(ctx, wtb.WorldState, "worker/linux-sbx")
	if err != nil {
		t.Fatal(err)
	}
	if cap.OwnerState != forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE {
		t.Fatalf("re-applied declaration changed owner state to %v", cap.OwnerState)
	}

	// A macOS-like Worker whose s4fs-ns CheckHost fails strips any spoofed
	// CapabilityPluginBuildSandbox token and does not advertise the capability.
	macS4fs := &stubPluginBuildSandboxRuntime{
		caps:    readyS4fs.caps,
		hostErr: forge_sandbox.ErrBackendUnavailable,
	}
	macReg, err := forge_sandbox.NewRegistry(ctx, macS4fs)
	if err != nil {
		t.Fatal(err)
	}
	macAdmission := NewWorkerAdmission(wtb.Engine, "worker/macos", wtb.Volume.GetPeerID(), "claim-mac", stopper)
	macAdmission.SetSandboxRegistry(macReg)
	if err := macAdmission.ApplyDeclaration(ctx, "devices/macos", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/macos",
		MilliCpu:        4000,
		MemoryBytes:     4 << 30,
		Backends:        []string{forge_sandbox.BackendDocker, forge_sandbox.CapabilityPluginBuildSandbox},
	}); err != nil {
		t.Fatal(err)
	}
	macCap, err := forge_runtime.LookupWorkerCapacity(ctx, wtb.WorldState, "worker/macos")
	if err != nil {
		t.Fatal(err)
	}
	if forge_sandbox.SupportsPluginBuildSandbox(macCap.GetBackends()) {
		t.Fatalf("spoofed non-sandbox worker unexpectedly advertised plugin build sandbox: %v", macCap.GetBackends())
	}

	// An unready Linux Worker declaring s4fs-ns whose CheckHost fails omits
	// CapabilityPluginBuildSandbox so scheduling refuses it for non-block builds.
	unreadyAdmission := NewWorkerAdmission(wtb.Engine, "worker/linux-unready", wtb.Volume.GetPeerID(), "claim-unready", stopper)
	unreadyAdmission.SetSandboxRegistry(macReg)
	if err := unreadyAdmission.ApplyDeclaration(ctx, "devices/linux-unready", &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: "worker/linux-unready",
		MilliCpu:        4000,
		MemoryBytes:     4 << 30,
		Backends:        []string{forge_sandbox.BackendDocker, forge_sandbox.BackendS4fsNs},
	}); err != nil {
		t.Fatal(err)
	}
	unreadyCap, err := forge_runtime.LookupWorkerCapacity(ctx, wtb.WorldState, "worker/linux-unready")
	if err != nil {
		t.Fatal(err)
	}
	if forge_sandbox.SupportsPluginBuildSandbox(unreadyCap.GetBackends()) {
		t.Fatalf("unready s4fs-ns worker unexpectedly advertised plugin build sandbox: %v", unreadyCap.GetBackends())
	}
}
