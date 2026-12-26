package forge_runtime

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/db/world"
)

// TestStopWorkerReservationsIgnoresOtherWorkersCorruptRecords checks that
// another Worker's invalid or corrupt reservation does not block
// StopWorkerReservations for this Worker, while this Worker's own invalid
// reservation still fails.
func TestStopWorkerReservationsIgnoresOtherWorkersCorruptRecords(t *testing.T) {
	ctx, eng, _ := newTestbed(t)

	stopper := newTestStopper()
	admission := NewWorldRuntimeAdmission(eng, stopper, time.Minute, time.Hour)

	claimed, err := admission.ClaimWorkerCapacity(ctx, "worker/a", selfRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.ObserveWorker(ctx, "worker/a", selfRef, claimed.OwnerEpoch, 4_000, 4<<30, []string{"docker"}, nil); err != nil {
		t.Fatal(err)
	}

	// Create one valid reservation for worker/a.
	resA, err := admission.Reserve(ctx, "worker/a", "exec/a1", testRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.Activate(ctx, resA.ObjectKey(), &BackendRuntimeIdentity{Backend: "docker", Id: "exec/a1"}); err != nil {
		t.Fatal(err)
	}

	// Plant two broken reservations that do NOT belong to worker/a:
	// 1. An invalid reservation explicitly owned by worker/b (missing lease).
	// 2. A completely corrupt non-Reservation block under the reservation prefix.
	otherInvalidKey := BuildReservationObjectKey("exec/b-invalid")
	corruptKey := BuildReservationObjectKey("exec/corrupt")
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		if err := persistReservation(ctx, ws, otherInvalidKey, &Reservation{
			WorkerObjectKey:    "worker/b",
			ExecutionObjectKey: "exec/b-invalid",
			Generation:         1,
			State:              ReservationState_RESERVATION_STATE_ACTIVE,
		}); err != nil {
			return err
		}
		_, _, err := world.AccessWorldObject(ctx, ws, corruptKey, true, func(bcs *block.Cursor) error {
			raw := []byte("not a reservation")
			bcs.SetBlock(byteslice.NewByteSlice(&raw), true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// StopWorkerReservations for worker/a must succeed and stop exec/a1 despite
	// worker/b's invalid reservation and the corrupt block.
	denied, err := admission.StopWorkerReservations(ctx, "worker/a", selfRef, claimed.OwnerEpoch)
	if denied != nil || err != nil {
		t.Fatalf("StopWorkerReservations(worker/a) = (denied=%v, err=%v), want (nil, nil)", denied, err)
	}
	if stopper.count("exec/a1") != 1 {
		t.Fatalf("stopped exec/a1 %d times, want 1", stopper.count("exec/a1"))
	}

	// Plant an invalid reservation owned by worker/a itself; StopWorkerReservations
	// must report an error for worker/a's own corrupt record.
	ownInvalidKey := BuildReservationObjectKey("exec/a-invalid")
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		return persistReservation(ctx, ws, ownInvalidKey, &Reservation{
			WorkerObjectKey:    "worker/a",
			ExecutionObjectKey: "exec/a-invalid",
			Generation:         1,
			State:              ReservationState_RESERVATION_STATE_ACTIVE,
		})
	}); err != nil {
		t.Fatal(err)
	}

	denied, err = admission.StopWorkerReservations(ctx, "worker/a", selfRef, claimed.OwnerEpoch)
	if denied != nil || err == nil {
		t.Fatalf("StopWorkerReservations(worker/a) with own invalid reservation = (denied=%v, err=%v), want non-nil err", denied, err)
	}
}
