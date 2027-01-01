package forge_runtime

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
)

// TestWorkerCapacitiesFollowsRoots checks that a repeated List reads only the
// records whose root changed, returns their new content, and forgets a record
// once the World no longer holds it.
func TestWorkerCapacitiesFollowsRoots(t *testing.T) {
	// Claim two Workers under a clock the test moves.
	ctx, base, _ := newTestbed(t)
	eng := &bodyReadEngine{Engine: base}
	admission := NewWorldRuntimeAdmission(base, newTestStopper(), time.Minute, time.Minute)
	now := time.Now()
	admission.SetTimeNow(func() time.Time { return now })
	for _, key := range []string{"worker/a", "worker/b"} {
		if _, err := admission.ClaimWorkerCapacity(ctx, key, selfRef); err != nil {
			t.Fatal(err)
		}
	}

	// List the records by Worker and check the bodies read and records held.
	var list WorkerCapacities
	check := func(step string, wantReads int64, want map[string]time.Time) {
		t.Helper()
		eng.reads.Store(0)
		var got []*WorkerCapacity
		if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
			var err error
			got, err = list.List(ctx, ws)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if reads := eng.reads.Load(); reads != wantReads {
			t.Fatalf("%s: read %d bodies, want %d", step, reads, wantReads)
		}
		if len(got) != len(want) || len(list.records) != len(want) {
			t.Fatalf("%s: listed %d records and holds %d, want %d", step, len(got), len(list.records), len(want))
		}
		for _, capacity := range got {
			if expires := capacity.OwnerLeaseExpiresAt.AsTime(); !expires.Equal(want[capacity.WorkerObjectKey]) {
				t.Fatalf("%s: %s expires at %v, want %v", step, capacity.WorkerObjectKey, expires, want[capacity.WorkerObjectKey])
			}
		}
	}
	first := now.Add(time.Minute)
	check("first list", 2, map[string]time.Time{"worker/a": first, "worker/b": first})
	check("unchanged", 0, map[string]time.Time{"worker/a": first, "worker/b": first})

	// Renew one claim, which changes only its record.
	now = now.Add(20 * time.Second)
	renewed := now.Add(time.Minute)
	if _, err := admission.RenewWorkerClaim(ctx, "worker/a", selfRef); err != nil {
		t.Fatal(err)
	}
	check("renewed", 1, map[string]time.Time{"worker/a": renewed, "worker/b": first})

	// Remove the other record, then claim its Worker again.
	if err := world.ExecTransaction(ctx, base, true, func(ctx context.Context, ws world.WorldState) error {
		return deleteWorkerCapacity(ctx, ws, "worker/b")
	}); err != nil {
		t.Fatal(err)
	}
	check("removed", 0, map[string]time.Time{"worker/a": renewed})
	if _, err := admission.ClaimWorkerCapacity(ctx, "worker/b", selfRef); err != nil {
		t.Fatal(err)
	}
	check("claimed again", 1, map[string]time.Time{"worker/a": renewed, "worker/b": renewed})
}
