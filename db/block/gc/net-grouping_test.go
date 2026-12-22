package block_gc

import (
	"bytes"
	"context"
	"maps"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// TestNetGroupingKeepsRecords checks that how many log pages share a netting
// slice changes no record: random pages, ups and downs of listed and unlisted
// blocks mixed, end in the same store netted one page at a time or many.
func TestNetGroupingKeepsRecords(t *testing.T) {
	for seed := range uint64(40) {
		// Net the same pages at the smallest share, which takes a page or two a
		// slice, and at the full budget.
		one, oneSlices := netRandomPages(t, seed, paceMaxShift+6)
		many, manySlices := netRandomPages(t, seed, 0)
		if oneSlices <= manySlices {
			t.Fatalf("seed %d netted in %d and %d slices, so it compared nothing", seed, oneSlices, manySlices)
		}
		if !maps.EqualFunc(one, many, bytes.Equal) {
			for key, value := range one {
				if other, ok := many[key]; !ok || !bytes.Equal(value, other) {
					t.Errorf("seed %d key %x: %x one page at a time, %x grouped", seed, key, value, other)
				}
			}
			t.Fatalf("seed %d left %d records one page at a time and %d grouped", seed, len(one), len(many))
		}
	}
}

// netRandomPages logs seed's random pages, nets them all at the pace shift, and
// returns every record left and the number of slices it took.
func netRandomPages(t *testing.T, seed uint64, shift uint) (map[string][]byte, int) {
	// Name the blocks and fix the clock and the random source.
	t.Helper()
	ctx, st, rng := t.Context(), newHeldTestStore(), rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a test's fixed seed.
	at := time.UnixMilli(1_700_000_000_000)
	refs := make([]*block.BlockRef, 40)
	for i := range refs {
		refs[i] = testRef(t, string(rune('a'+i)))
	}
	err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// List two of three blocks.
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		for i, ref := range refs {
			if i%3 != 0 {
				if err := rec.PutChildren(ctx, ref, nil); err != nil {
					return err
				}
			}
		}

		// Give each block up to two ups with as many downs, and a quarter of
		// them a down of the implied holder, which ends a listed one queued.
		var ups, owed [][]byte
		for i, ref := range refs {
			key := BlockKey(ref)
			for range rng.IntN(3) {
				ups, owed = append(ups, key), append(owed, key)
			}
			if i%4 == 0 {
				owed = append(owed, key)
			}
		}

		// Append them in random order on random pages.
		rng.Shuffle(len(ups), func(i, j int) { ups[i], ups[j] = ups[j], ups[i] })
		rng.Shuffle(len(owed), func(i, j int) { owed[i], owed[j] = owed[j], owed[i] })
		for len(ups)+len(owed) != 0 {
			u, d := min(len(ups), rng.IntN(5)), min(len(owed), rng.IntN(5))
			if err := rec.appendLogs(ctx, state, at, ups[:u], owed[:d]); err != nil {
				return err
			}
			ups, owed = ups[u:], owed[d:]
		}
		return rec.SetState(ctx, state)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Net every page.
	col := NewCollector(st, CollectorOptions{
		Grace: time.Minute,
		Now:   func() time.Time { return at.Add(time.Hour) },
	})
	col.pace.shift = shift
	slices, queued := 0, uint64(0)
	for full := true; full; slices++ {
		res := &CollectResult{}
		err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
			var err error
			full, err = col.net(ctx, rec, res)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Underflows != 0 {
			t.Fatalf("seed %d took a count below zero", seed)
		}
		queued += res.Queued
	}
	if queued == 0 {
		t.Fatalf("seed %d queued no block", seed)
	}
	return dumpRecords(ctx, t, st), slices
}

// dumpRecords returns every record of st by key.
func dumpRecords(ctx context.Context, t *testing.T, st *heldTestStore) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte)
	err := st.View(ctx, func(rec *Records) error {
		return rec.tx.ScanPrefix(ctx, st.prefix, func(key, value []byte) error {
			out[string(key)] = bytes.Clone(value)
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
