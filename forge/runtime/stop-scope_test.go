package forge_runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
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

// plantReservationBody stores body as the reservation of an execution and
// returns its object key.
func plantReservationBody(t *testing.T, ctx context.Context, eng world.Engine, execution, body string) string {
	// Replace the record with the body.
	t.Helper()
	key, raw := BuildReservationObjectKey(execution), []byte(body)
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(byteslice.NewByteSlice(&raw), true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return key
}

// TestOwnUndecodableReservationBlocksDrain checks that a Worker whose own
// reservation decodes only in part neither reports its runtimes stopped nor
// deletes its capacity, for both stored formats.
func TestOwnUndecodableReservationBlocksDrain(t *testing.T) {
	// Encode a reservation whose body ends in the middle of a field.
	encoded, err := (&Reservation{WorkerObjectKey: "worker/a", ExecutionObjectKey: "exec/a1"}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"legacy lease":     `{"workerObjectKey":"worker/a","executionObjectKey":"exec/a1","generation":1,"state":2,"leaseExpiresAt":"never"}`,
		"legacy placement": `{"workerObjectKey":"worker/a","executionObjectKey":"exec/a1","generation":1,"state":2,"placement":7}`,
		"protobuf":         string(encoded[:len(encoded)-1]),
	} {
		t.Run(name, func(t *testing.T) {
			// Claim a Worker, plant the record and start draining.
			ctx, eng, _ := newTestbed(t)
			admission := NewWorldRuntimeAdmission(eng, newTestStopper(), time.Minute, time.Hour)
			claimed, err := admission.ClaimWorkerCapacity(ctx, "worker/a", selfRef)
			if err != nil {
				t.Fatal(err)
			}
			plantReservationBody(t, ctx, eng, "exec/a1", body)
			if _, err := admission.BeginDrainCapacity(ctx, "worker/a", selfRef, claimed.OwnerEpoch); err != nil {
				t.Fatal(err)
			}

			// The stop and the drain both fail on it.
			var corrupt *recordDecodeError
			if _, err := admission.StopWorkerReservations(ctx, "worker/a", selfRef, claimed.OwnerEpoch); !errors.As(err, &corrupt) {
				t.Fatalf("StopWorkerReservations: %v, want a decode error", err)
			}
			if err := admission.CompleteDrainCapacity(ctx, "worker/a", selfRef, claimed.OwnerEpoch); !errors.As(err, &corrupt) {
				t.Fatalf("CompleteDrainCapacity: %v, want a decode error", err)
			}

			// The capacity record remains.
			if _, err := admission.LookupWorkerCapacityAdmission(ctx, "worker/a"); err != nil {
				t.Fatalf("capacity after the refused drain: %v", err)
			}
		})
	}
}

// unreadableWorldState fails every read of World storage with err.
type unreadableWorldState struct {
	world.WorldState
	err error
}

// AccessWorldState fails the read.
func (s *unreadableWorldState) AccessWorldState(context.Context, *bucket.ObjectRef, func(*bucket_lookup.Cursor) error) error {
	return s.err
}

// TestReservationScanReturnsReadErrors checks that a scan does not take a
// reservation it could not read for another Worker's.
func TestReservationScanReturnsReadErrors(t *testing.T) {
	ctx, eng, _ := newTestbed(t)
	key := plantReservationBody(t, ctx, eng, "exec/b", `{"workerObjectKey":"worker/b"}`)
	errRead := errors.New("connection lost")
	if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := lookupReservationForWorker(ctx, &unreadableWorldState{WorldState: ws, err: errRead}, key, "worker/a")
		return err
	}); !errors.Is(err, errRead) {
		t.Fatalf("lookup = %v, want the read error", err)
	}
}

// TestRenewWorkerReservationsIgnoresOtherWorkersCorruptRecords checks that
// another Worker's corrupt reservations do not stop this Worker's lease
// renewal, while its own corrupt reservation fails it.
func TestRenewWorkerReservationsIgnoresOtherWorkersCorruptRecords(t *testing.T) {
	// Run one runtime on a claimed Worker.
	ctx, eng, _ := newTestbed(t)
	admission := NewWorldRuntimeAdmission(eng, newTestStopper(), time.Minute, time.Hour)
	claimed, err := admission.ClaimWorkerCapacity(ctx, "worker/a", selfRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.ObserveWorker(ctx, "worker/a", selfRef, claimed.OwnerEpoch, 4_000, 4<<30, []string{"docker"}, nil); err != nil {
		t.Fatal(err)
	}
	reserved, err := admission.Reserve(ctx, "worker/a", "exec/a1", testRequest)
	if err != nil {
		t.Fatal(err)
	}
	before, err := admission.Activate(ctx, reserved.ObjectKey(), &BackendRuntimeIdentity{Backend: "docker", Id: "exec/a1"})
	if err != nil {
		t.Fatal(err)
	}

	// Plant corrupt records of another Worker and of no Worker.
	plantReservationBody(t, ctx, eng, "exec/0-invalid", `{"workerObjectKey":"worker/b","state":2}`)
	plantReservationBody(t, ctx, eng, "exec/0-lease", `{"workerObjectKey":"worker/b","leaseExpiresAt":"never"}`)
	plantReservationBody(t, ctx, eng, "exec/0-unreadable", "not a reservation")

	// Renewal still extends this Worker's lease.
	if err := admission.RenewWorkerReservations(ctx, "worker/a", selfRef); err != nil {
		t.Fatalf("renew beside other Workers' corrupt records: %v", err)
	}
	after, err := admission.LookupReservation(ctx, reserved.ObjectKey())
	if err != nil {
		t.Fatal(err)
	}
	if !after.LeaseExpiresAt.AsTime().After(before.LeaseExpiresAt.AsTime()) {
		t.Fatalf("lease expires at %v after renewal, want later than %v", after.LeaseExpiresAt.AsTime(), before.LeaseExpiresAt.AsTime())
	}

	// The Worker's own corrupt record is reported.
	plantReservationBody(t, ctx, eng, "exec/a2", `{"workerObjectKey":"worker/a","leaseExpiresAt":"never"}`)
	if err := admission.RenewWorkerReservations(ctx, "worker/a", selfRef); err == nil {
		t.Fatal("renewal ignored this Worker's own corrupt reservation")
	}
}

// bodyReadEngine counts the object bodies read through its transactions.
type bodyReadEngine struct {
	world.Engine
	// reads counts the reads of World storage, one per object body.
	reads atomic.Int64
}

// NewTransaction opens a transaction whose body reads count.
func (e *bodyReadEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	return &bodyReadTx{Tx: tx, reads: &e.reads}, nil
}

// bodyReadTx counts the object bodies read through one transaction.
type bodyReadTx struct {
	world.Tx
	// reads is the engine's counter.
	reads *atomic.Int64
}

// AccessWorldState counts the read and passes it on.
func (t *bodyReadTx) AccessWorldState(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error {
	t.reads.Add(1)
	return t.Tx.AccessWorldState(ctx, ref, cb)
}

// TestRenewWorkerReservationsReadsUnchangedRecordsOnce checks that renewal
// reads the body of a record with no lease to renew only once, and reads it
// again once the record changes to hold one.
func TestRenewWorkerReservationsReadsUnchangedRecordsOnce(t *testing.T) {
	// Claim a Worker through an engine that counts body reads.
	ctx, base, _ := newTestbed(t)
	eng := &bodyReadEngine{Engine: base}
	admission := NewWorldRuntimeAdmission(eng, newTestStopper(), time.Minute, time.Hour)
	claimed, err := admission.ClaimWorkerCapacity(ctx, "worker/a", selfRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.ObserveWorker(ctx, "worker/a", selfRef, claimed.OwnerEpoch, 4_000, 4<<30, []string{"docker"}, nil); err != nil {
		t.Fatal(err)
	}

	// Leave one released record of this Worker, one record of another Worker
	// and one that does not decode.
	released, err := admission.Reserve(ctx, "worker/a", "exec/a1", testRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.StopAndRelease(ctx, selfRef, claimed.OwnerEpoch, released.ObjectKey(), released.Generation); err != nil {
		t.Fatal(err)
	}
	plantReservationBody(t, ctx, base, "exec/b1", `{"workerObjectKey":"worker/b","state":2}`)
	plantReservationBody(t, ctx, base, "exec/corrupt", "not a reservation")

	// The first renewal reads each body, and the next reads none.
	for pass, want := range []int64{3, 0} {
		eng.reads.Store(0)
		if err := admission.RenewWorkerReservations(ctx, "worker/a", selfRef); err != nil {
			t.Fatal(err)
		}
		if got := eng.reads.Load(); got != want {
			t.Fatalf("renewal %d read %d bodies, want %d", pass, got, want)
		}
	}

	// Reserve again under the released record's key. Renewal extends the lease
	// of the new generation.
	before, err := admission.Reserve(ctx, "worker/a", "exec/a1", testRequest)
	if err != nil {
		t.Fatal(err)
	}
	if before.ObjectKey() != released.ObjectKey() {
		t.Fatalf("reserved %s, want the released record %s", before.ObjectKey(), released.ObjectKey())
	}
	for range 2 {
		if err := admission.RenewWorkerReservations(ctx, "worker/a", selfRef); err != nil {
			t.Fatal(err)
		}
		after, err := admission.LookupReservation(ctx, before.ObjectKey())
		if err != nil {
			t.Fatal(err)
		}
		if !after.LeaseExpiresAt.AsTime().After(before.LeaseExpiresAt.AsTime()) {
			t.Fatalf("lease expires at %v after renewal, want later than %v", after.LeaseExpiresAt.AsTime(), before.LeaseExpiresAt.AsTime())
		}
		before = after
	}
}
