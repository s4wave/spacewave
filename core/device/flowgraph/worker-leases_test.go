//go:build !js

package device_flowgraph

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
)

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

// TestClaimCandidatesFollowWorkerLeases checks that a pass's World view reruns
// when a Worker capacity record changes or is removed, reads only the changed
// body, and then waits for the earliest lease the World holds.
func TestClaimCandidatesFollowWorkerLeases(t *testing.T) {
	// Claim two Workers, the second with the later lease.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	start := time.Now()
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/a", ClaimID: "claim"}
	claim := func(worker string, lease time.Duration) {
		t.Helper()
		admission := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, nil, 0, lease)
		admission.SetTimeNow(func() time.Time { return start })
		if _, err := admission.ClaimWorkerCapacity(ctx, worker, ref); err != nil {
			t.Fatal(err)
		}
	}
	claim("worker/a", time.Minute)
	claim("worker/b", 3*time.Minute)

	// Run the candidate read as the reconcile loop's view.
	type pass struct {
		reads  int64
		expiry time.Time
	}
	counted := &bodyReadEngine{Engine: tb.Engine}
	engine := world.NewReadTrackingEngine(counted)
	r := &Reconciler{engine: engine, now: func() time.Time { return start }}
	passes := make(chan pass, 8)
	done := make(chan error, 1)
	go func() {
		done <- world.WatchView(ctx, engine, func(viewCtx context.Context, _ world.WorldState) error {
			counted.reads.Store(0)
			r.nextExpiry = time.Time{}
			if err := world.ExecTransaction(viewCtx, engine, false, func(ctx context.Context, ws world.WorldState) error {
				_, err := r.readClaimCandidates(ctx, ws)
				return err
			}); err != nil {
				return err
			}
			passes <- pass{reads: counted.reads.Load(), expiry: r.nextExpiry}
			return nil
		})
	}()
	expect := func(step string, reads int64, lease time.Duration) {
		t.Helper()
		select {
		case got := <-passes:
			if got.reads != reads || !got.expiry.Equal(start.Add(lease)) {
				t.Fatalf("%s: read %d bodies, next expiry in %v, want %d and %v", step, got.reads, got.expiry.Sub(start), reads, lease)
			}
		case err := <-done:
			t.Fatalf("%s: view ended: %v", step, err)
		case <-ctx.Done():
			t.Fatalf("%s: the view did not run", step)
		}
	}
	expect("first pass", 2, time.Minute)

	// Extend the earliest lease, which reruns the view on the new deadline.
	claim("worker/a", 2*time.Minute)
	expect("extended lease", 1, 2*time.Minute)

	// Remove that record, which leaves the other Worker's deadline.
	commit(t, ctx, tb.Engine, func(tx world.Tx) error {
		_, err := tx.DeleteObject(ctx, forge_runtime.BuildWorkerCapacityObjectKey("worker/a"))
		return err
	})
	expect("removed record", 0, 3*time.Minute)
}
