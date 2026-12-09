package forge_lib_sandbox_test

import (
	"context"

	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// worldAdmissionAdapter wires forge_lib_sandbox.Admission directly to
// forge_runtime.WorldRuntimeAdmission for real Reservation ledger tests.
type worldAdmissionAdapter struct {
	// adm is the real World-backed Forge runtime admission ledger.
	adm *forge_runtime.WorldRuntimeAdmission
	// workerKey is the Forge Worker object key.
	workerKey string
	// ref is the Worker's active owner claim reference.
	ref forge_runtime.WorkerClaimRef
	// epoch is the Worker's active owner epoch.
	epoch uint64
}

// Reserve debits capacity in forge/runtime's real World ledger.
func (a *worldAdmissionAdapter) Reserve(
	ctx context.Context,
	executionKey string,
	backendID string,
	spec *forge_sandbox.SandboxSpec,
	_ forge_lib_sandbox.Waiting,
) (forge_lib_sandbox.Reservation, error) {
	res, err := a.adm.ReserveForClaim(ctx, a.workerKey, executionKey, spec.ResourceRequest(backendID), a.ref, a.epoch)
	if err != nil {
		return nil, err
	}
	return &worldReservationAdapter{
		adm:        a.adm,
		ref:        a.ref,
		epoch:      a.epoch,
		key:        res.ObjectKey(),
		generation: res.Generation,
		runtimeID:  "rt-" + executionKey,
		backendID:  backendID,
	}, nil
}

// worldReservationAdapter fences one Reservation generation against StopAndRelease.
type worldReservationAdapter struct {
	// adm is the real World-backed Forge runtime admission ledger.
	adm *forge_runtime.WorldRuntimeAdmission
	// ref is the Worker's active owner claim reference.
	ref forge_runtime.WorkerClaimRef
	// epoch is the Worker's active owner epoch.
	epoch uint64
	// key is the durable Reservation object key.
	key string
	// generation is the fenced Reservation generation.
	generation uint64
	// runtimeID is the deterministic runtime identifier.
	runtimeID string
	// backendID is the selected backend identifier.
	backendID string
}

// ReservationObjectKey returns the durable Reservation object key.
func (r *worldReservationAdapter) ReservationObjectKey() string { return r.key }

// Generation returns the fenced Reservation generation.
func (r *worldReservationAdapter) Generation() uint64 { return r.generation }

// Devices returns no extra devices in this test double.
func (r *worldReservationAdapter) Devices() []string { return nil }

// Launch activates the Reservation with BackendRuntimeIdentity before starting.
func (r *worldReservationAdapter) Launch(
	ctx context.Context,
	start func(runtimeID string) (*forge_runtime.BackendRuntimeIdentity, error),
) error {
	identity := &forge_runtime.BackendRuntimeIdentity{Backend: r.backendID, Id: r.runtimeID}
	if _, err := r.adm.ActivateForClaim(ctx, r.key, identity, r.ref, r.epoch); err != nil {
		return err
	}
	_, err := start(r.runtimeID)
	return err
}

// Release invokes forge/runtime's StopAndRelease to confirm cleanup and credit capacity.
func (r *worldReservationAdapter) Release(ctx context.Context) (*forge_runtime.CleanupReceipt, error) {
	return r.adm.StopAndRelease(ctx, r.ref, r.epoch, r.key, r.generation)
}

// _ is a type assertion
var (
	_ forge_lib_sandbox.Admission   = (*worldAdmissionAdapter)(nil)
	_ forge_lib_sandbox.Reservation = (*worldReservationAdapter)(nil)
)
