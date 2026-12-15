package kvtx

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// testAdoptionListlessResumed runs, as subtest "listless block noted before a
// restart", adoptions that note W, a block stored without a child list, in a
// settle slice that commits, then stop before the settle's last slice. A run
// that takes the cursor over proves W's holders from the cursor's Listless:
// it ignores the hold of H, a listed block the counts prove unheld, and
// refuses while P, a listed parent under a root, holds H. A cursor that lacks
// W, as one an older build wrote, or that passed its bound refuses too.
func testAdoptionListlessResumed(t *testing.T) {
	t.Run("listless block noted before a restart", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			// live holds H under a listed parent P that a root holds.
			live bool
			// damage changes the cursor the stopped run left, or is nil.
			damage func(cur *block_gc.AdoptCursor)
			// refuse is the text the refusal names, or empty when the
			// resumed run adopts the Volume.
			refuse string
		}{
			{name: "garbage holder"},
			{name: "holder under a listed parent", live: true, refuse: "held by block "},
			{name: "cursor an older build wrote", damage: func(cur *block_gc.AdoptCursor) {
				cur.Listless = nil
			}, refuse: "lacks some listless blocks"},
			{name: "cursor past its bound", damage: func(cur *block_gc.AdoptCursor) {
				cur.ListlessOver = true
			}, refuse: "ancestry passed its bound"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				testListlessResumedCase(t, tc.live, tc.damage, tc.refuse)
			})
		}
	})
}

// testListlessResumedCase stores R under a root, H referencing W, and loose
// blocks so the settle takes many one-step slices, drops W's child list, and
// stops an adoption once a committed settle slice noted W. It damages the
// cursor with damage, unless nil, then resumes the run and checks that it
// adopts and frees H, or refuses naming refuse.
func testListlessResumedCase(t *testing.T, live bool, damage func(cur *block_gc.AdoptCursor), refuse string) {
	// Open an unadopted Volume.
	ctx := t.Context()
	store := newGuardedStore(t)
	setUnadopted(t, store)
	v, clk := openUnadoptedVolume(t, store)

	// Build the tree, with P over H when a live parent holds it.
	tr := testTree{}
	w := tr.add(t, "W")
	tr.add(t, "H", "W")
	tr.add(t, "R")
	names := append([]string{"W", "H", "R"}, looseNames(40)...)
	for _, name := range looseNames(40) {
		tr.add(t, name)
	}
	roots := []block.NamedRoot{{Name: "keep", Ref: tr["R"].Ref}}
	if live {
		tr.add(t, "P", "H")
		names = append(names, "P")
		roots = append(roots, block.NamedRoot{Name: "main", Ref: tr["P"].Ref})
	}

	// Store the tree, then drop W's child list.
	if err := v.SetBucketRoots(ctx, "b", tr.entries(names...), roots); err != nil {
		t.Fatal(err)
	}
	err := collectorStore{v: v}.Update(ctx, func(rec *block_gc.Records, _ block.StoreOps) error {
		return rec.DeleteChildren(ctx, w)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Stop the adoption before the first transaction after a committed
	// settle slice noted W's holder, with settle records left. A one
	// nanosecond budget ends each slice after one step.
	adoptCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	wKey := block_gc.BlockKey(w)
	var stopped *block_gc.AdoptCursor
	stop := func() {
		// Cancel once, at the first cursor past W's note.
		if stopped != nil {
			return
		}
		state := livenessState(t, v)
		cur := state.GetAdoptCursor()
		if state.GetAdoption() == block_gc.Adoption_ADOPTION_ADOPTING &&
			cur.GetPhase() == block_gc.AdoptPhase_ADOPT_PHASE_SETTLE && cur.GetUnknown() != 0 && len(cur.GetAfter()) != 0 {
			stopped = cur
			cancel()
		}
	}

	// Run the adoption, checking the cursor before each transaction from
	// the mark on.
	at := make(map[int]func())
	for i := adoptMark; i < adoptMark+400; i++ {
		at[i] = stop
	}
	probe := &adoptProbe{Store: collectorStore{v: v}, at: at, budget: time.Nanosecond}
	if _, err := block_gc.Adopt(adoptCtx, probe, v.now); !errors.Is(err, context.Canceled) || stopped == nil {
		t.Fatalf("adopt = %v, stopped at %v; want canceled inside the settle after W was noted", err, stopped)
	}
	if stopped.GetUnknown() != 1 || !slices.ContainsFunc(stopped.GetListless(), func(key []byte) bool { return bytes.Equal(key, wKey) }) {
		t.Fatalf("stopped cursor %v does not record W's holder and W", stopped)
	}

	// Damage the cursor the stopped run left.
	if damage != nil {
		err := collectorStore{v: v}.Update(ctx, func(rec *block_gc.Records, _ block.StoreOps) error {
			// Rewrite the state with the damaged cursor.
			state, err := rec.GetState(ctx)
			if err != nil {
				return err
			}
			damage(state.GetAdoptCursor())
			return rec.SetState(ctx, state)
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// A run that takes the cursor over adopts, ignoring H's hold, or
	// refuses, leaving every block stored.
	resumed := &adoptProbe{Store: collectorStore{v: v}, budget: time.Nanosecond}
	res, err := block_gc.Adopt(ctx, resumed, v.now)
	if refuse != "" {
		if !errors.Is(err, block_gc.ErrAdoptUnknown) || res.Ignored != 0 || !strings.Contains(err.Error(), refuse) {
			t.Fatalf("resumed adopt = %+v err %v, want a refusal naming %q", res, err, refuse)
		}
		if live && !strings.Contains(err.Error(), tr["H"].Ref.MarshalString()) {
			t.Fatalf("resumed adopt refused with %v, want H named", err)
		}
		if state := livenessState(t, v); state.GetAdoption() == block_gc.Adoption_ADOPTION_ADOPTED {
			t.Fatalf("state %v after the refusal, want not adopted", state)
		}
		requireStored(t, v, tr, true, names...)
		return
	}
	if err != nil || res.Unknown != 1 || res.Ignored != 1 {
		t.Fatalf("resumed adopt = %+v err %v, want W's one holder ignored", res, err)
	}

	// The collector frees H and keeps W.
	clk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireStored(t, v, tr, false, "H")
	requireStored(t, v, tr, true, "W", "R")
}
