package block_gc

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// TestSettleFailedProofSkipsWriter checks that a settle whose flip proof already
// failed reports its hold without taking the writer for the flip, and that an
// owed recount still takes it, since the flip's transaction returns the Volume to
// unadopted. The pass's front scan takes the writer once in both.
func TestSettleFailedProofSkipsWriter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		recount bool
		hold    FlipHold
		// held is the writers the pass takes: the front scan's, and the flip's.
		held int
	}{
		{name: "grace", hold: FlipHoldGrace, held: 1},
		{name: "recount", recount: true, hold: FlipHoldRecount, held: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Adopt an Open Volume an hour ago with its run complete.
			ctx, st := t.Context(), &upkeepCountingStore{heldTestStore: newHeldTestStore()}
			err := st.heldTestStore.Update(ctx, func(rec *Records, _ block.StoreOps) error {
				state := &LivenessState{
					Adoption:                   Adoption_ADOPTION_ADOPTED,
					AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
					Generation:                 Generation_GENERATION_OPEN,
					GenerationVerifierRevision: ListVerifierRevision,
					Frees:                      true,
					OpenEpoch:                  1,
					HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
				}
				if err := rec.tx.Set(ctx, rec.key(kindUnmarked), nil); err != nil {
					return err
				}
				return rec.SetState(ctx, state)
			})
			if err != nil {
				t.Fatal(err)
			}

			// Finish the run and the seeding while the grace period holds the
			// flip.
			col := NewCollector(st, CollectorOptions{Frees: true, Grace: 24 * time.Hour})
			settle := func() CollectResult {
				t.Helper()
				st.held = 0
				var res CollectResult
				if _, err := col.settle(ctx, func() bool { return false }, &res); err != nil {
					t.Fatal(err)
				}
				return res
			}
			if res := settle(); res.FlipHold != FlipHoldGrace {
				t.Fatalf("first settle held %v, want grace", res.FlipHold)
			}

			// End the grace period with a recount owed, when the case asks.
			if tc.recount {
				col.opts.Grace = time.Millisecond
				err := st.heldTestStore.Update(ctx, func(rec *Records, _ block.StoreOps) error {
					state, err := rec.GetState(ctx)
					if err != nil {
						return err
					}
					return rec.noteRewrite(ctx, state)
				})
				if err != nil {
					t.Fatal(err)
				}
			}

			// Count the writers of the next pass, which only scans the front and
			// tries the flip.
			res := settle()
			if res.FlipHold != tc.hold || st.held != tc.held || res.Unadopted != tc.recount {
				t.Fatalf("settle held %v with %d writers, unadopted %v; want %v with %d, unadopted %v",
					res.FlipHold, st.held, res.Unadopted, tc.hold, tc.held, tc.recount)
			}
		})
	}
}
