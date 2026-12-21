package kvtx

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/s4db"
)

// testLivenessAdoptionPuts checks adoption slices that user puts land
// inside: a copied put unioning into a list being adopted, a logging put
// inside each phase's slice, and the log heads move under a put.
func testLivenessAdoptionPuts(t *testing.T) {
	t.Helper()

	t.Run("adoption stopped inside a list a copied put unions", func(t *testing.T) {
		// A root holds P, whose stored list names only every other one
		// of its 48 children. A timed adoption stops inside P's list,
		// counting its first chunk. A copied put of P then unions the
		// missing children back, both before and after the child the
		// count stopped at. The put logs the holders of those before it,
		// the resumed count reads those after it, and the adoption agrees
		// with a clean recount of the same records.
		store := newGuardedStore(t)
		setUnadopted(t, store)
		v, vclk := openUnadoptedVolume(t, store)
		ctx := t.Context()
		tr := testTree{}
		var names []string
		var kids []*block.BlockRef
		for i := range 48 {
			name := "K" + strconv.Itoa(i)
			kids = append(kids, tr.add(t, name))
			names = append(names, name)
		}
		p := tr.add(t, "P", names...)
		names = append(names, "P")
		if err := v.SetBucketRoots(ctx, "b", tr.entries(names...), []block.NamedRoot{{Name: "main", Ref: p}}); err != nil {
			t.Fatal(err)
		}
		if _, err := v.Adopt(ctx); err != nil {
			t.Fatal(err)
		}

		// Cut P's stored list to every other child in key order.
		slices.SortFunc(kids, func(a, b *block.BlockRef) int {
			return bytes.Compare(block_gc.BlockKey(a), block_gc.BlockKey(b))
		})
		var kept []*block.BlockRef
		for i := 0; i < len(kids); i += 2 {
			kept = append(kept, kids[i])
		}
		tx, err := store.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		listKey := slices.Concat(livenessPrefix, []byte{'c'}, block_gc.BlockKey(p))
		if err := tx.Set(ctx, listKey, block_gc.EncodeChildren(kept)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}

		// Run a timed adoption until a slice stops inside P's list.
		markUnadopted(t, v)
		adoptCtx, cancel := context.WithCancel(ctx)
		stopped := func() {
			if bytes.Equal(livenessState(t, v).GetAdoptCursor().GetList(), block_gc.BlockKey(p)) {
				cancel()
			}
		}
		at := make(map[int]func())
		for i := range 400 {
			at[i+1] = stopped
		}
		probe := &adoptProbe{Store: collectorStore{v: v}, at: at, budget: time.Nanosecond}
		_, err = block_gc.Adopt(adoptCtx, probe, v.now)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("adopt = %v, want canceled inside P's list", err)
		}
		child := livenessState(t, v).GetAdoptCursor().GetChild()
		var below, above int
		for i := 1; i < len(kids); i += 2 {
			if bytes.Compare(block_gc.BlockKey(kids[i]), child) <= 0 {
				below++
			} else {
				above++
			}
		}
		if below == 0 || above == 0 {
			t.Fatalf("the count stopped with %d missing children before its child and %d after, want both", below, above)
		}

		// Put P again as a copy, with all its children as refs.
		copied := *tr["P"]
		copied.RefsKnown = false
		if _, err := v.PutBlockBatch(ctx, []*block.PutBatchEntry{&copied}); err != nil {
			t.Fatal(err)
		}

		// The adoption finishes, and once the logs net its counts match
		// a clean recount's, and every child stays stored.
		if _, err := v.Adopt(ctx); err != nil {
			t.Fatal(err)
		}
		clean := copyAll(t, store)
		vc, clk := openUnadoptedVolume(t, clean)
		markUnadopted(t, vc)
		if _, err := vc.Adopt(ctx); err != nil {
			t.Fatal(err)
		}
		vclk.Add(block_gc.DefaultGrace + time.Second)
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v)
		collectAll(t, vc)
		if got, want := adoptedRecords(t, store), adoptedRecords(t, clean); !maps.Equal(got, want) {
			t.Fatalf("adoption stopped inside a unioned list differs from a clean one: %q", recordsDiff(got, want))
		}
		requireStored(t, v, tr, true, names...)
	})

	t.Run("optimistic adoption slice a copied put lands inside", func(t *testing.T) {
		// On s4db an adoption's count slices read a snapshot without the
		// store's writer. A root holds P, whose stored list names every
		// other one of its 16 children. Inside the first child count
		// slice, after its snapshot opened, a copied put of P unions the
		// missing children back and commits. The slice read P's list
		// under its snapshot, so its commit conflicts and it runs again,
		// and the adoption agrees with a clean recount of the same
		// records: no child loses the holder the put gave it.
		db, err := s4db.Open(filepath.Join(t.TempDir(), "adopt.s4db"), s4db.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		store := newOrderedSeekGuard(t, db)
		setUnadopted(t, store)
		v, vclk := openUnadoptedVolume(t, store)
		ctx := t.Context()
		tr := testTree{}
		var names []string
		var kids []*block.BlockRef
		for i := range 16 {
			name := "K" + strconv.Itoa(i)
			kids = append(kids, tr.add(t, name))
			names = append(names, name)
		}
		p := tr.add(t, "P", names...)
		names = append(names, "P")
		if err := v.SetBucketRoots(ctx, "b", tr.entries(names...), []block.NamedRoot{{Name: "main", Ref: p}}); err != nil {
			t.Fatal(err)
		}
		if _, err := v.Adopt(ctx); err != nil {
			t.Fatal(err)
		}

		// Cut P's stored list to every other child.
		var kept []*block.BlockRef
		for i := 0; i < len(kids); i += 2 {
			kept = append(kept, kids[i])
		}
		tx, err := store.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		listKey := slices.Concat(livenessPrefix, []byte{'c'}, block_gc.BlockKey(p))
		if err := tx.Set(ctx, listKey, block_gc.EncodeChildren(kept)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}

		// Adopt, putting P again as a copy inside the first child count
		// slice's snapshot.
		markUnadopted(t, v)
		put, advanced := false, false
		probe := &adoptProbe{Store: collectorStore{v: v}, budget: time.Hour, inside: func(rec *block_gc.Records) {
			state, err := rec.GetState(ctx)
			if err != nil || state.GetAdoptCursor().GetPhase() != block_gc.AdoptPhase_ADOPT_PHASE_CHILDREN {
				return
			}
			if put {
				// The retry must commit a short prefix despite the hour budget.
				advanced = advanced || len(state.GetAdoptCursor().GetAfter()) != 0
				return
			}
			put = true
			copied := *tr["P"]
			copied.RefsKnown = false
			if _, err := v.PutBlockBatch(ctx, []*block.PutBatchEntry{&copied}); err != nil {
				t.Error(err)
			}
		}}
		if _, err := block_gc.Adopt(ctx, probe, v.now); err != nil {
			t.Fatal(err)
		}
		if !put || probe.reruns == 0 || !advanced {
			t.Fatalf("put=%v reruns=%d advanced=%v, want a short committed retry", put, probe.reruns, advanced)
		}

		// Once the logs net, the counts match a clean recount's, and
		// every child stays stored.
		clean := copyAll(t, store)
		vc, clk := openUnadoptedVolume(t, clean)
		markUnadopted(t, vc)
		if _, err := vc.Adopt(ctx); err != nil {
			t.Fatal(err)
		}
		vclk.Add(block_gc.DefaultGrace + time.Second)
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v)
		collectAll(t, vc)
		if got, want := adoptedRecords(t, store), adoptedRecords(t, clean); !maps.Equal(got, want) {
			t.Fatalf("adoption around a put inside its slice differs from a clean one: %q", recordsDiff(got, want))
		}
		requireStored(t, v, tr, true, names...)
	})

	t.Run("adoption slices a logging put lands inside run once", func(t *testing.T) {
		// On s4db under the split layout, a put of a stored block logs an
		// up and a down, moving only log pages and the LogHeads record,
		// which no roots or children slice reads. So a put landing inside
		// the first slice of each of those phases, after its snapshot
		// opened, leaves the slice to commit on its first run. Under the
		// state layout the same put rewrites the state record, which every
		// slice reads, so the slices run again.
		for _, layout := range []string{"split", "state"} {
			t.Setenv(block_gc.LogHeadsEnv, layout)
			db, err := s4db.Open(filepath.Join(t.TempDir(), layout+".s4db"), s4db.Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			store := newOrderedSeekGuard(t, db)
			setUnadopted(t, store)
			v, _ := openUnadoptedVolume(t, store)
			ctx := t.Context()
			tr := testTree{}
			tr.add(t, "C")
			p := tr.add(t, "P", "C")
			z := tr.add(t, "Z")
			roots := []block.NamedRoot{{Name: "main", Ref: p}, {Name: "z", Ref: z}}
			if err := v.SetBucketRoots(ctx, "b", tr.entries("C", "P", "Z"), roots); err != nil {
				t.Fatal(err)
			}
			if _, err := v.Adopt(ctx); err != nil {
				t.Fatal(err)
			}

			// Adopt again, putting Z again inside the first slice of each
			// count phase.
			markUnadopted(t, v)
			puts := map[block_gc.AdoptPhase]bool{}
			probe := &adoptProbe{Store: collectorStore{v: v}}
			probe.inside = func(rec *block_gc.Records) {
				state, err := rec.GetState(ctx)
				phase := state.GetAdoptCursor().GetPhase()
				if err != nil || state.GetAdoption() != block_gc.Adoption_ADOPTION_ADOPTING || puts[phase] || phase == block_gc.AdoptPhase_ADOPT_PHASE_SETTLE {
					return
				}
				puts[phase] = true
				if err := v.SetBucketRoots(ctx, "b", tr.entries("Z"), nil); err != nil {
					t.Error(err)
				}
			}
			if _, err := block_gc.Adopt(ctx, probe, v.now); err != nil {
				t.Fatal(err)
			}
			if len(puts) != 2 || (probe.reruns == 0) != (layout == "split") {
				t.Fatalf("under the %s layout puts landed inside %v and the slices ran %d extra times", layout, puts, probe.reruns)
			}
			requireStored(t, v, tr, true, "C", "P", "Z")
		}
	})

	t.Run("a settle slice under a put in every run finishes", func(t *testing.T) {
		// On s4db the settle reads the log heads for a block it leaves at
		// zero and in its last transaction, as a ripe sequence must, so a
		// put that logs, landing inside a run, makes it conflict. With a put
		// landing inside every run, the slice still finishes: after a few
		// conflicts it runs once holding the writer, which no put lands
		// inside. That held run here reads on past its bound, as a body
		// meeting cold pages would: its reads fail at the bound, it releases
		// the writer to the waiting put, and an optimistic run commits. With
		// kvtx.BackgroundHoldEnv off it reruns once per put.
		db, err := s4db.Open(filepath.Join(t.TempDir(), "settle.s4db"), s4db.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		store := newOrderedSeekGuard(t, db)
		setUnadopted(t, store)
		v, _ := openUnadoptedVolume(t, store)
		ctx := t.Context()
		tr := testTree{}
		p := tr.add(t, "P")
		tr.add(t, "G")
		roots := []block.NamedRoot{{Name: "main", Ref: p}}
		if err := v.SetBucketRoots(ctx, "b", tr.entries("P", "G"), roots); err != nil {
			t.Fatal(err)
		}
		if _, err := v.Adopt(ctx); err != nil {
			t.Fatal(err)
		}

		// Adopt again, starting a put of P inside each settle run, up to a
		// limit far past the conflict bound, and reading in the run until
		// the put publishes its up or a read fails. An optimistic run's
		// reads never fail, and its put publishes; a held run's put cannot
		// publish, and its reads fail at the bound. So each run's mode is
		// read from those events, not a timer, and the puts stop after the
		// held run.
		markUnadopted(t, v)
		const putLimit = 40
		var puts []chan error
		var held time.Duration
		var heldPut chan time.Duration
		probe := &adoptProbe{Store: collectorStore{v: v}}
		probe.inside = func(rec *block_gc.Records) {
			// Put only inside the settle, up to the limit, until a run held
			// the writer.
			start := time.Now()
			state, err := rec.GetState(ctx)
			if err != nil || state.GetAdoptCursor().GetPhase() != block_gc.AdoptPhase_ADOPT_PHASE_SETTLE || len(puts) == putLimit || held != 0 {
				return
			}

			// Start the put, timing it from the run's start.
			_, before := rawLiveness(t, store)
			done, took := make(chan error, 1), make(chan time.Duration, 1)
			puts = append(puts, done)
			go func() {
				err := v.SetBucketRoots(ctx, "b", tr.entries("P"), nil)
				took <- time.Since(start)
				done <- err
			}()

			// Read until the put's up publishes or a read fails.
			for deadline := start.Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if _, heads := rawLiveness(t, store); heads.GetUpSeq() > before.GetUpSeq() {
					return
				}
				if _, err := rec.GetState(ctx); err != nil {
					held, heldPut = time.Since(start), took
					return
				}
			}
			held = -1
		}
		if _, err := block_gc.Adopt(ctx, probe, v.now); err != nil {
			t.Fatal(err)
		}
		for _, done := range puts {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}

		// After at least three conflicts a run held the writer, its reads
		// failed at the bound, the put behind it ran then, and an
		// optimistic run committed.
		switch {
		case held == 0:
			t.Fatalf("%d puts landed inside the settle, and no run held the writer", len(puts))
		case held < 0 || held > 250*time.Millisecond:
			t.Fatalf("the held run's reads failed after %v, want near the 50 ms bound", held)
		case probe.maxRuns < 5:
			t.Fatalf("one transaction ran %d times, want 3 conflicts, a held run and its rerun", probe.maxRuns)
		}
		if took := <-heldPut; took > time.Second {
			t.Fatalf("the put behind the held run took %v, want the writer back near the bound", took)
		}
		requireStored(t, v, tr, true, "P", "G")
	})

	t.Run("the log heads move reads what a put writes", func(t *testing.T) {
		// The open moves the heads holding the writer, so no put lands
		// inside the move. This runs the move optimistically instead, to
		// check that it reads every record a put writes: on s4db a Volume
		// adopted under the state layout moves its heads to the split
		// layout, and a put of a stored block lands inside the move's
		// transaction after its snapshot opened. The move read the state
		// the put rewrote, so it runs again, and the heads it writes cover
		// the put's pages: the next put appends after them.
		t.Setenv(block_gc.LogHeadsEnv, "state")
		db, err := s4db.Open(filepath.Join(t.TempDir(), "move.s4db"), s4db.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		store := newOrderedSeekGuard(t, db)
		v, _ := openLivenessVolume(t, store, true)
		waitAdopted(t, v)
		ctx := t.Context()
		tr := testTree{}
		tr.add(t, "C")
		r := tr.add(t, "R", "C")
		if err := v.SetBucketRoots(ctx, "b", tr.entries("C", "R"), []block.NamedRoot{{Name: "main", Ref: r}}); err != nil {
			t.Fatal(err)
		}
		reput := func() {
			t.Helper()
			if err := v.SetBucketRoots(ctx, "b", tr.entries("C"), nil); err != nil {
				t.Fatal(err)
			}
		}
		before := livenessHeads(t, v)

		// Move with a put inside the first run.
		put := false
		probe := &adoptProbe{Store: collectorStore{v: v}, inside: func(*block_gc.Records) {
			if !put {
				put = true
				reput()
			}
		}}
		state, err := block_gc.SetLogLayout(ctx, upkeepUpdate{probe}, true)
		if err != nil {
			t.Fatal(err)
		}
		heads := livenessHeads(t, v)
		if !put || probe.reruns == 0 || !state.GetLogHeads() || heads.GetUpSeq() != before.GetUpSeq()+1 || heads.GetDownSeq() != before.GetDownSeq()+1 {
			t.Fatalf("a move with a put inside ran %d extra times and left split %v and heads %v from %v, want a rerun, split and one more page each",
				probe.reruns, state.GetLogHeads(), heads, before)
		}

		// The next put appends after the moved heads.
		reput()
		if got := livenessHeads(t, v); got.GetUpSeq() != heads.GetUpSeq()+1 || got.GetDownSeq() != heads.GetDownSeq()+1 {
			t.Fatalf("a put after the move moved the heads %v to %v", heads, got)
		}
		collectAll(t, v)
		requireReads(t, v, tr, "C", "R")
	})
}
