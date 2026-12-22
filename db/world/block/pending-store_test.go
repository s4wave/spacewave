//go:build !js && !wasip1

package world_block

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
)

// pendingTree builds blocks bottom up for a PendingStore test, each referencing
// the children given.
type pendingTree map[string]*block.PutBatchEntry

// add builds the block name over children and returns it.
func (tr pendingTree) add(t *testing.T, name string, children ...string) *block.PutBatchEntry {
	t.Helper()
	data := []byte("pending " + name)
	refs := make([]*block.BlockRef, 0, len(children))
	for _, c := range children {
		refs = append(refs, tr[c].Ref)
		data = append(data, tr[c].Ref.MarshalString()...)
	}
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := &block.PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true}
	tr[name] = e
	return e
}

// ref returns the reference of the block name.
func (tr pendingTree) ref(name string) *block.BlockRef {
	return tr[name].Ref
}

// TestPendingStoreRunThrough checks on a Volume that frees with a 1ns grace
// that a PendingStore stores only the trees a root moves onto or a stage puts:
// a replaced unstaged tree never reaches the Volume, a root move stores its
// tree in the move, a pin holds the tree it pins, a sweep forgets what no live
// root reaches, the kept trees list the stored blocks they reference, a
// pinned tree stays kept after its root moves on, a stage stores its tree at
// once and the move referencing it stores nothing again, a kept block another
// writer's held block references stays kept through its own landing so the
// holder's landing stores it again, a tree that outgrows
// the bound is held under its writer's stage until its root lands, and a
// flush holds the tree it stores until the move that references it, after
// which a move stores a tree whose flush ended again. Collection between every step frees no block a root, stage
// or pin reaches.
func TestPendingStoreRunThrough(t *testing.T) {
	f := newVolumeFixture(t)
	ctx := t.Context()
	ps := block.NewPendingStore(f.store, 1<<20)
	tr := pendingTree{}
	put := func(store block.StoreOps, names ...string) {
		t.Helper()
		entries := make([]*block.PutBatchEntry, len(names))
		for i, name := range names {
			entries[i] = tr[name]
		}
		if _, err := store.PutBlockBatch(ctx, entries); err != nil {
			t.Fatal(err)
		}
	}
	stored := func(want bool, names ...string) {
		t.Helper()
		for _, name := range names {
			if got := f.stored(t, tr.ref(name)); got != want {
				t.Fatalf("block %s stored=%v, want %v", name, got, want)
			}
		}
	}

	// Two Worlds that share E stay in memory and readable.
	tr.add(t, "E")
	tr.add(t, "C1", "E")
	tr.add(t, "R1", "C1")
	tr.add(t, "C2", "E")
	tr.add(t, "R2", "C2")
	put(ps, "E", "C1", "R1", "C2", "R2")
	stored(false, "E", "C1", "R1", "C2", "R2")
	if _, found, err := ps.GetBlock(ctx, tr.ref("R1")); err != nil || !found {
		t.Fatalf("a kept block read %v %v", found, err)
	}

	// A root on the second World stores its tree in the move. The replaced
	// first World never reaches the Volume, and collection keeps the held
	// tree.
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-test", Ref: tr.ref("R2")}}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	stored(true, "E", "C2", "R2")
	stored(false, "C1", "R1")

	// A sweep from the live root forgets the replaced tree.
	ps.Sweep([]*block.BlockRef{tr.ref("R2")}, ps.SweepMark())
	if n := ps.KeptBytes(); n != 0 {
		t.Fatalf("sweep kept %d bytes, want 0", n)
	}

	// A pin on a kept World holds its tree in memory with no write: a sweep
	// that no live root of it reaches keeps it while the pin holds, a pin and
	// release leaves a live World kept, and a sweep after the release forgets
	// it.
	tr.add(t, "C3", "E")
	tr.add(t, "R3", "C3")
	put(ps, "C3", "R3")
	release, err := ps.PinRoot(ctx, tr.ref("R3"))
	if err != nil {
		t.Fatal(err)
	}
	ps.Sweep(nil, ps.SweepMark())
	stored(false, "C3", "R3")
	kept := func(want bool, names ...string) {
		t.Helper()
		for _, name := range names {
			if _, found, err := ps.GetBlock(ctx, tr.ref(name)); err != nil || found != want {
				t.Fatalf("block %s kept=%v err=%v, want %v", name, found, err, want)
			}
		}
	}
	kept(true, "C3", "R3")
	release()
	f.collect(t)
	ps.Sweep([]*block.BlockRef{tr.ref("R3")}, ps.SweepMark())
	kept(true, "C3", "R3")
	ps.Sweep(nil, ps.SweepMark())
	kept(false, "C3", "R3")
	stored(true, "E")

	// The kept trees list the stored blocks they reference. A pinned kept
	// World and the kept tree below it stay kept after a move stores them, so
	// after the root moves on it still reads from memory.
	frontier := func(want ...string) {
		t.Helper()
		var got []string
		err := ps.ListStoredFrontier(func(ref *block.BlockRef) error {
			got = append(got, ref.MarshalString())
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		wantRefs := make([]string, len(want))
		for i, name := range want {
			wantRefs[i] = tr.ref(name).MarshalString()
		}
		if !slices.Equal(got, wantRefs) {
			t.Fatalf("stored frontier %v, want %v", got, want)
		}
	}
	tr.add(t, "C4", "E")
	tr.add(t, "R4", "C4")
	put(ps, "C4", "R4")
	frontier("E")
	release, err = ps.PinRoot(ctx, tr.ref("R4"))
	if err != nil {
		t.Fatal(err)
	}
	moves := []block.NamedRoot{
		{Name: "pending-frontier", Ref: tr.ref("R4")},
		{Name: "pending-frontier", Previous: tr.ref("R4")},
	}
	for _, move := range moves {
		if err := ps.SetRoots(ctx, nil, []block.NamedRoot{move}); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := ps.Unflushed(tr.ref("R4")); !ok {
		t.Fatal("the pinned World left memory when its root landed")
	}
	frontier("E")
	kept(true, "C4", "R4")

	// A removed held block leaves its references unknown, and counts as a
	// forget. The landed pin moved to the inner store, so pin a kept root
	// that has not landed.
	tr.add(t, "R5", "C4")
	put(ps, "R5")
	release5, err := ps.PinRoot(ctx, tr.ref("R5"))
	if err != nil {
		t.Fatal(err)
	}
	forgets := ps.Forgets()
	if err := ps.RmBlock(ctx, tr.ref("R5")); err != nil {
		t.Fatal(err)
	}
	if err := ps.ListStoredFrontier(func(*block.BlockRef) error { return nil }); !errors.Is(err, block.ErrHeldUnknown) {
		t.Fatalf("frontier with a removed held block: %v, want ErrHeldUnknown", err)
	}
	if ps.Forgets() == forgets {
		t.Fatal("RmBlock did not count a forget")
	}
	release5()
	release()
	ps.Sweep(nil, ps.SweepMark())
	frontier()

	// Kept blocks past the frontier budget, 1<<17 child refs, list nothing.
	broad := &block.PutBatchEntry{Data: []byte("pending broad"), RefsKnown: true}
	broad.Ref, err = block.BuildBlockRef(broad.Data, nil)
	if err != nil {
		t.Fatal(err)
	}
	broad.Refs = slices.Repeat([]*block.BlockRef{tr.ref("E")}, 1<<17+1)
	if _, err := ps.PutBlockBatch(ctx, []*block.PutBatchEntry{broad}); err != nil {
		t.Fatal(err)
	}
	if err := ps.ListStoredFrontier(func(*block.BlockRef) error { return nil }); !errors.Is(err, block.ErrHeldUnknown) {
		t.Fatalf("frontier past the budget: %v, want ErrHeldUnknown", err)
	}
	forgets = ps.Forgets()
	ps.Sweep(nil, ps.SweepMark())
	if ps.Forgets() == forgets {
		t.Fatal("a sweep that forgot a block did not count a forget")
	}
	frontier()

	// With SetKeepStaged on, a writer's pages kept through its stage
	// survive a sweep that took its mark and gathered its live roots before
	// the writer admitted the root referencing them and ended its stage.
	ps.SetKeepStaged(true)
	tr.add(t, "D")
	tr.add(t, "RD", "D")
	writer, releaseWriter, err := ps.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	put(writer, "D")
	raceMark := ps.SweepMark()
	put(ps, "RD")
	releaseWriter()
	ps.Sweep(nil, raceMark)
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-race", Ref: tr.ref("RD")}}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	stored(true, "D", "RD")

	// A root on a new entry referencing kept trees, as a block referencing
	// several payload roots is, stores the trees with the entry.
	tr.add(t, "P1")
	tr.add(t, "P2", "E")
	held := tr.add(t, "H", "P1", "P2")
	put(ps, "P1", "P2")
	if err := ps.SetRoots(ctx, []*block.PutBatchEntry{held}, []block.NamedRoot{{Name: "pending-held", Ref: held.Ref}}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	stored(true, "H", "P1", "P2", "E")
	if n := ps.KeptBytes(); n != 0 {
		t.Fatalf("a root move kept %d bytes, want 0", n)
	}

	// A block kept after a sweep's mark survives it: its root may be one the
	// sweep's caller gathered its live roots before.
	tr.add(t, "M1")
	mark := ps.SweepMark()
	put(ps, "M1")
	ps.Sweep(nil, mark)
	if _, found, err := ps.GetBlock(ctx, tr.ref("M1")); err != nil || !found {
		t.Fatalf("sweep forgot a block kept after its mark: %v %v", found, err)
	}
	ps.Sweep(nil, ps.SweepMark())

	// A tree a writer's stage put survives a sweep that no live root of it
	// reaches until the stage is released.
	tr.add(t, "S1")
	tr.add(t, "S2", "S1")
	building, releaseBuilding, err := ps.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	put(building, "S1", "S2")
	ps.Sweep(nil, ps.SweepMark())
	for _, name := range []string{"S1", "S2"} {
		if _, found, err := ps.GetBlock(ctx, tr.ref(name)); err != nil || !found {
			t.Fatalf("sweep forgot %s while its stage was open: %v %v", name, found, err)
		}
	}
	releaseBuilding()
	ps.Sweep(nil, ps.SweepMark())
	if n := ps.KeptBytes(); n != 0 {
		t.Fatalf("sweep after the stage ended kept %d bytes, want 0", n)
	}

	// A stage that puts H8 over a kept X8 it did not put keeps X8 in memory
	// through a landing that stores X8 under a root that then moves off, and
	// a collection, so the move onto H8 stores X8 again.
	tr.add(t, "X8")
	tr.add(t, "H8", "X8")
	put(ps, "X8")
	holding, releaseHolding, err := ps.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	put(holding, "H8")
	move := func(name string, ref, prev *block.BlockRef) {
		t.Helper()
		if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: name, Ref: ref, Previous: prev}}); err != nil {
			t.Fatal(err)
		}
	}
	move("pending-land", tr.ref("X8"), nil)
	move("pending-land", nil, tr.ref("X8"))
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	move("pending-main", tr.ref("H8"), nil)
	releaseHolding()
	f.collect(t)
	stored(true, "H8", "X8")
	ps.Sweep(nil, ps.SweepMark())
	if n := ps.KeptBytes(); n != 0 {
		t.Fatalf("sweep after the holding stage ended kept %d bytes, want 0", n)
	}

	// Trees that land while first pins walk a long kept chain leave memory
	// whole once the walks end: a landing defers its tree, parents first,
	// and the deferred forget of each parent frees its child. Pins start and
	// end in a loop, so some begin while the last walk forgets.
	overlap := block.NewPendingStore(f.store, 64<<20)
	overlapChain := make([]string, 0, 60000)
	chainBytes := 0
	for i := range cap(overlapChain) {
		name := "O" + strconv.Itoa(i)
		if i == 0 {
			tr.add(t, name)
		} else {
			tr.add(t, name, overlapChain[i-1])
		}
		overlapChain = append(overlapChain, name)
		chainBytes += len(tr[name].Data)
	}
	put(overlap, overlapChain...)
	head := tr.ref(overlapChain[len(overlapChain)-1])
	var walks atomic.Uint64
	stopPins := make(chan struct{})
	pinsDone := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stopPins:
				pinsDone <- nil
				return
			default:
			}
			releasePin, err := overlap.PinRoot(ctx, head)
			if err != nil {
				pinsDone <- err
				return
			}
			releasePin()
			walks.Add(1)
		}
	}()
	var prevRoot *block.BlockRef
	for i := 0; walks.Load() < 3; i++ {
		x, p := "OX"+strconv.Itoa(i), "OP"+strconv.Itoa(i)
		tr.add(t, x)
		tr.add(t, p, x)
		put(overlap, x, p)
		if err := overlap.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-overlap", Ref: tr.ref(p), Previous: prevRoot}}); err != nil {
			t.Fatal(err)
		}
		prevRoot = tr.ref(p)
	}
	close(stopPins)
	if err := <-pinsDone; err != nil {
		t.Fatal(err)
	}
	if n := overlap.KeptBytes(); n != chainBytes {
		t.Fatalf("landings during pin walks kept %d bytes beyond the pinned chain", n-chainBytes)
	}

	// A landing under a history root forgets the tree it stored even while a
	// newer kept tree shares a block with it, but not a block an open stage's
	// block references. The newer tree's landing stores only its own block.
	tr.add(t, "S9")
	tr.add(t, "G9")
	tr.add(t, "O9", "S9", "G9")
	tr.add(t, "N9", "S9")
	tr.add(t, "H9", "G9")
	put(ps, "S9")
	put(ps, "G9")
	put(ps, "O9")
	put(ps, "N9")
	guarding, releaseGuarding, err := ps.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	put(guarding, "H9")
	history := func(ref, prev *block.BlockRef) {
		t.Helper()
		if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-history", Ref: ref, Previous: prev, History: true}}); err != nil {
			t.Fatal(err)
		}
	}
	keeps := func(want bool, names ...string) {
		t.Helper()
		for _, name := range names {
			if _, kept := ps.Unflushed(tr.ref(name)); kept != want {
				t.Fatalf("%s kept = %v, want %v", name, kept, want)
			}
		}
	}
	history(tr.ref("O9"), nil)
	keeps(false, "O9", "S9")
	keeps(true, "N9", "G9", "H9")
	history(tr.ref("N9"), tr.ref("O9"))
	f.collect(t)
	stored(true, "N9", "S9")
	stored(false, "O9")
	move("pending-guarded", tr.ref("H9"), nil)
	releaseGuarding()
	f.collect(t)
	stored(true, "H9", "G9")
	ps.Sweep(nil, ps.SweepMark())
	if n := ps.KeptBytes(); n != 0 {
		t.Fatalf("sweep after the guarding stage ended kept %d bytes, want 0", n)
	}
	move("pending-guarded", nil, tr.ref("H9"))
	history(nil, tr.ref("N9"))

	// A memory pin on a replaced kept root keeps its tree through sweeps,
	// writes nothing, and lets a landing forget the blocks it stores.
	tr.add(t, "S10")
	tr.add(t, "U10")
	tr.add(t, "P10", "S10", "U10")
	tr.add(t, "Q10", "S10")
	put(ps, "S10")
	put(ps, "U10")
	put(ps, "P10")
	put(ps, "Q10")
	releaseMemory, err := ps.PinRoot(block.WithMemoryPin(ctx), tr.ref("P10"))
	if err != nil {
		t.Fatal(err)
	}
	history(tr.ref("Q10"), nil)
	ps.Sweep(nil, ps.SweepMark())
	keeps(true, "P10", "U10")
	keeps(false, "Q10", "S10")
	stored(false, "P10", "U10")
	releaseMemory()
	releaseMemory()
	ps.Sweep(nil, ps.SweepMark())
	keeps(false, "P10", "U10")
	history(nil, tr.ref("Q10"))
	ps.SetKeepStaged(false)

	// A stage stores each put at once, with the kept blocks below it, and
	// keeps none of it, so the move that later references the staged root
	// stores nothing: a staged build adopted under a writer's turn costs
	// that turn no write. A sweep that forgets the kept page the build
	// references, and a collection, while the stage is open free nothing it
	// stored but a block the stage released, and the root holds the tree
	// after the stage ends.
	leased, ok := f.store.(leasedStore)
	if !ok {
		t.Fatal("the Volume bucket holds no leased roots")
	}
	counted := &hookedRoots{leasedStore: leased}
	cps := block.NewPendingStore(counted, 1<<20)
	tr.add(t, "B0")
	tr.add(t, "BH", "B0")
	put(cps, "B0", "BH")
	tr.add(t, "B1", "B0")
	tr.add(t, "B2", "B1")
	tr.add(t, "BR", "B2", "B0")
	staging, releaseStaging, err := cps.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	put(staging, "B1", "B2", "B0", "BR")
	stored(true, "B0", "B1", "B2", "BR")
	stored(false, "BH")
	if n, want := cps.KeptBytes(), len(tr["B0"].Data)+len(tr["BH"].Data); n != want {
		t.Fatalf("a stage kept %d bytes, want the head's %d", n, want)
	}
	tr.add(t, "BX")
	put(staging, "BX")
	if err := block.ReleaseRoots(ctx, staging, []*block.BlockRef{tr.ref("BX")}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	stored(false, "BX")
	cps.Sweep(nil, cps.SweepMark())
	f.collect(t)
	stored(true, "B0", "B1", "B2", "BR")
	counted.entries = 0
	if err := cps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-staged", Ref: tr.ref("BR")}}); err != nil {
		t.Fatal(err)
	}
	if counted.entries != 0 {
		t.Fatalf("the move naming a staged root stored %d blocks again, want 0", counted.entries)
	}
	releaseStaging()
	f.collect(t)
	stored(true, "B0", "B1", "B2", "BR")

	// A flush stores a kept tree under its stage before the root move, so a
	// collection between the two frees none of it, and the move puts none of
	// it again and drops it from memory.
	tr.add(t, "F1")
	tr.add(t, "RF", "F1")
	put(ps, "F1", "RF")
	endFlush, _, _, err := ps.Flush(ctx, []*block.BlockRef{tr.ref("RF")})
	if err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	stored(true, "F1", "RF")
	kept(true, "F1", "RF")
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-flush", Ref: tr.ref("RF")}}); err != nil {
		t.Fatal(err)
	}
	endFlush()
	f.collect(t)
	stored(true, "F1", "RF")
	if n := ps.KeptBytes(); n != 0 {
		t.Fatalf("a flushed root move kept %d bytes, want 0", n)
	}

	// A flush released with no move leaves its tree kept and unheld, so a
	// collection frees the stored copy, and a later move stores it again.
	tr.add(t, "G1")
	tr.add(t, "RG", "G1")
	put(ps, "G1", "RG")
	endFlush, _, _, err = ps.Flush(ctx, []*block.BlockRef{tr.ref("RG")})
	if err != nil {
		t.Fatal(err)
	}
	endFlush()
	f.collect(t)
	kept(true, "G1", "RG")
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-reflush", Ref: tr.ref("RG")}}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	stored(true, "G1", "RG")

	// A move that leaves out a flushed tree holds the flush's stage until it
	// lands: the flush ending and a collection running after the move left
	// the tree out and before it reaches the Volume free none of it.
	hooked := &hookedRoots{leasedStore: leased}
	hps := block.NewPendingStore(hooked, 1<<20)
	tr.add(t, "K1")
	tr.add(t, "RK", "K1")
	put(hps, "K1", "RK")
	endFlush, _, _, err = hps.Flush(ctx, []*block.BlockRef{tr.ref("RK")})
	if err != nil {
		t.Fatal(err)
	}
	hooked.before = func() {
		endFlush()
		f.collect(t)
	}
	if err := hps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-skip", Ref: tr.ref("RK")}}); err != nil {
		t.Fatal(err)
	}
	hooked.before = nil
	f.collect(t)
	stored(true, "K1", "RK")

	// A flush that left out another flush's tree keeps that flush's stage
	// until its own release: the first flush's move landing, its release,
	// its root moving off and a collection free none of the tree before the
	// second flush's move references it.
	tr.add(t, "S1")
	tr.add(t, "RS", "S1")
	put(ps, "S1", "RS")
	endFirst, _, _, err := ps.Flush(ctx, []*block.BlockRef{tr.ref("RS")})
	if err != nil {
		t.Fatal(err)
	}
	endSecond, _, _, err := ps.Flush(ctx, []*block.BlockRef{tr.ref("RS")})
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-first", Ref: tr.ref("RS")}}); err != nil {
		t.Fatal(err)
	}
	endFirst()
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-first", Previous: tr.ref("RS")}}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-second", Ref: tr.ref("RS")}}); err != nil {
		t.Fatal(err)
	}
	endSecond()
	f.collect(t)
	stored(true, "S1", "RS")

	// A tree past the bound puts the kept blocks under its overflowing
	// parent with it, under the writer's stage, and keeps them in memory
	// for the kept Worlds that reference them. The stage holds them across
	// a collection until the root lands, and the root holds them after the
	// stage ends.
	small := block.NewPendingStore(f.store, len(tr.add(t, "X").Data))
	small.SetKeepStaged(true)
	tr.add(t, "C4", "X")
	tr.add(t, "R4", "C4")

	// The same tree put with no stage is refused whole, storing and keeping
	// nothing: no stage would hold the overflow in the inner store.
	if _, err := small.PutBlockBatch(ctx, []*block.PutBatchEntry{tr["X"], tr["C4"], tr["R4"]}); !errors.Is(err, block.ErrUnheldPut) {
		t.Fatalf("unstaged overflow returned %v, want ErrUnheldPut", err)
	}
	stored(false, "X", "C4", "R4")
	if n := small.KeptBytes(); n != 0 {
		t.Fatalf("the refused overflow kept %d bytes", n)
	}
	stage, releaseStage, err := small.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	put(stage, "X", "C4", "R4")
	stored(true, "X", "C4", "R4")
	if n := small.KeptBytes(); n != len(tr["X"].Data) {
		t.Fatalf("the overflow kept %d bytes of the tree it stored, want %d", n, len(tr["X"].Data))
	}
	f.collect(t)
	stored(true, "X", "C4", "R4")
	if err := small.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-overflow", Ref: tr.ref("R4")}}); err != nil {
		t.Fatal(err)
	}
	releaseStage()
	f.collect(t)
	stored(true, "X", "C4", "R4")

	// A pin taken while a sweep walks keeps its tree: the sweep read the
	// held set before the pin, and the pin holds only the target's root, so
	// the sweep must walk from the holds again where it drops. A released
	// tree leaves memory by the second sweep after the release. A long kept
	// chain the sweep walks from its live root widens the window, and each
	// round pins the target just after a sweep ends, as the next one starts.
	wide := block.NewPendingStore(f.store, 64<<20)
	chain := make([]string, 0, 5000)
	for i := range cap(chain) {
		name := "W" + strconv.Itoa(i)
		if i == 0 {
			tr.add(t, name)
		} else {
			tr.add(t, name, chain[i-1])
		}
		chain = append(chain, name)
	}
	put(wide, chain...)
	target := []string{"PL0", "PL1", "PC0", "PC1", "PT"}
	tr.add(t, "PL0")
	tr.add(t, "PL1")
	tr.add(t, "PC0", "PL0", "PL1")
	tr.add(t, "PC1", "PL1")
	tr.add(t, "PT", "PC0", "PC1")
	keptIn := func(ps *block.PendingStore, names []string) (n int) {
		t.Helper()
		for _, name := range names {
			_, found, err := ps.GetBlock(ctx, tr.ref(name))
			if err != nil {
				t.Fatal(err)
			}
			if found {
				n++
			}
		}
		return n
	}
	var sweeps atomic.Uint64
	stop := make(chan struct{})
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		live := []*block.BlockRef{tr.ref(chain[len(chain)-1])}
		for {
			select {
			case <-stop:
				return
			default:
			}
			wide.Sweep(live, wide.SweepMark())
			sweeps.Add(1)
		}
	}()
	waitSweeps := func(n uint64) {
		t.Helper()
		target := sweeps.Load() + n
		deadline := time.Now().Add(10 * time.Second)
		for sweeps.Load() < target {
			if time.Now().After(deadline) {
				t.Fatal("sweeps stalled")
			}
			runtime.Gosched()
		}
	}
	var pinned int
	for round := range 50 {
		// Keep the target, and let a sweep take a mark after its put.
		put(wide, target...)
		waitSweeps(1)

		// Pin it as the next sweep starts, and check its tree stays kept
		// until that sweep and the one after end. A sweep drops a tree
		// whole, so one that dropped it before the pin leaves nothing to
		// pin, and the round puts it again.
		releasePin, err := wide.PinRoot(ctx, tr.ref("PT"))
		if errors.Is(err, block.ErrNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		pinned++
		waitSweeps(2)
		if n := keptIn(wide, target); n != len(target) {
			t.Fatalf("round %d: sweeps kept %d of the %d pinned blocks", round, n, len(target))
		}
		releasePin()
		waitSweeps(2)
		if n := keptIn(wide, target); n != 0 {
			t.Fatalf("round %d: sweeps kept %d released blocks", round, n)
		}
	}
	close(stop)
	<-swept
	if pinned == 0 {
		t.Fatal("no round pinned the kept target")
	}

	// Releasing the roots frees both trees, and the audit finds nothing at
	// risk.
	err = f.store.SetRoots(ctx, nil, []block.NamedRoot{
		{Name: "pending-test", Previous: tr.ref("R2")},
		{Name: "pending-overflow", Previous: tr.ref("R4")},
		{Name: "pending-held", Previous: tr.ref("H")},
		{Name: "pending-race", Previous: tr.ref("RD")},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	stored(false, "E", "C2", "R2", "X", "C4", "R4", "H", "P1", "P2", "D", "RD")
	audit, err := f.volume.Audit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if audit.LiveQueued != 0 || audit.Undercount != 0 {
		t.Fatalf("audit found live blocks at risk: queued=%d undercount=%d", audit.LiveQueued, audit.Undercount)
	}

	// A repeat pin and its release on a pinned kept tree allocate the same
	// over 1x and 10x kept blocks: it shares the first pin's hold and walks
	// nothing under the lock every put and lookup waits on.
	pin1, pin10 := measureKeptPin(t, f.store, 1000), measureKeptPin(t, f.store, 10000)
	t.Logf("repeat kept pin: %v allocations over 1x blocks, %v over 10x", pin1, pin10)
	if pin10 > pin1+2 {
		t.Fatalf("a repeat pin of a kept tree of 10x blocks made %v allocations, of 1x %v", pin10, pin1)
	}
}

// measureKeptPin keeps a tree of n blocks, four children per block, in a
// PendingStore over store, pins its root, and returns the allocations of a
// second pin and release of the root.
func measureKeptPin(t *testing.T, store block.StoreOps, n int) float64 {
	// Keep the tree, built from its leaves up.
	t.Helper()
	ctx := t.Context()
	ps := block.NewPendingStore(store, 64<<20)
	entries := make([]*block.PutBatchEntry, n)
	for i := n - 1; i >= 0; i-- {
		var refs []*block.BlockRef
		for c := 4*i + 1; c <= 4*i+4 && c < n; c++ {
			refs = append(refs, entries[c].Ref)
		}
		data := []byte("kept pin " + strconv.Itoa(i))
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		entries[i] = &block.PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true}
	}
	if _, err := ps.PutBlockBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}

	// Pin its root, then pin and release it again.
	root := entries[0].Ref
	first, err := ps.PinRoot(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	return testing.AllocsPerRun(20, func() {
		release, err := ps.PinRoot(ctx, root)
		if err != nil {
			t.Fatal(err)
		}
		release()
	})
}

// BenchmarkPendingStoreFirstPin times a first pin and its release on a kept
// tree at the keep bounds, 4 KB blocks with four children each, and reports
// the longest put a concurrent writer made meanwhile: the pin walks and holds
// the whole tree, under the lock every put waits on.
func BenchmarkPendingStoreFirstPin(b *testing.B) {
	for _, bound := range []int{16 << 20, 64 << 20} {
		b.Run(strconv.Itoa(bound>>20)+"MiB", func(b *testing.B) {
			// Keep the tree, built from its leaves up.
			ctx := b.Context()
			ps := block.NewPendingStore(newVolumeFixture(b).store, bound+(1<<20))
			n := bound / 4096
			entries := make([]*block.PutBatchEntry, n)
			for i := n - 1; i >= 0; i-- {
				var refs []*block.BlockRef
				for c := 4*i + 1; c <= 4*i+4 && c < n; c++ {
					refs = append(refs, entries[c].Ref)
				}
				data := make([]byte, 4096)
				copy(data, "kept pin "+strconv.Itoa(i))
				ref, err := block.BuildBlockRef(data, nil)
				if err != nil {
					b.Fatal(err)
				}
				entries[i] = &block.PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true}
			}
			if _, err := ps.PutBlockBatch(ctx, entries); err != nil {
				b.Fatal(err)
			}

			// Put a small block in a loop meanwhile, noting the longest put:
			// how long a writer waits behind the pin.
			data := []byte("first pin writer")
			ref, err := block.BuildBlockRef(data, nil)
			if err != nil {
				b.Fatal(err)
			}
			writes := []*block.PutBatchEntry{{Ref: ref, Data: data, RefsKnown: true}}
			stop, done := make(chan struct{}), make(chan time.Duration)
			go func() {
				var longest time.Duration
				for {
					select {
					case <-stop:
						done <- longest
						return
					default:
					}
					start := time.Now()
					_, _ = ps.PutBlockBatch(ctx, writes)
					longest = max(longest, time.Since(start))
				}
			}()

			// Pin and release the root, a first pin each time.
			root := entries[0].Ref
			for b.Loop() {
				release, err := ps.PinRoot(ctx, root)
				if err != nil {
					b.Fatal(err)
				}
				release()
			}
			close(stop)
			b.ReportMetric(float64((<-done).Microseconds()), "max-put-us")
		})
	}
}

// leasedStore is a store that holds leased roots, such as a Volume bucket.
type leasedStore interface {
	block.StoreOps
	block.LeasedRoots
}

// hookedRoots runs before, when set, ahead of each root move it passes on,
// counts the entries the moves store, and keeps the store's stages and pins.
type hookedRoots struct {
	leasedStore
	// before runs ahead of the next root moves.
	before func()
	// entries counts the entries the root moves stored.
	entries int
}

// SetRoots runs before, counts the entries, then moves the roots.
func (h *hookedRoots) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	h.entries += len(entries)
	if h.before != nil {
		h.before()
	}
	return h.leasedStore.SetRoots(ctx, entries, roots)
}

// TestPendingStorePinOutlivesLanding tries to make a collection free a block
// below a pinned kept World after a landing stores the World and its root
// moves on: a pin taken before the landing, a pin taken on the stored World
// while another hold keeps it in memory, and a child stored before the pin
// must all read back until the pins end, and be freed after.
func TestPendingStorePinOutlivesLanding(t *testing.T) {
	f := newVolumeFixture(t)
	ctx := t.Context()
	ps := block.NewPendingStore(f.store, 1<<20)
	tr := pendingTree{}
	put := func(names ...string) {
		t.Helper()
		entries := make([]*block.PutBatchEntry, len(names))
		for i, name := range names {
			entries[i] = tr[name]
		}
		if _, err := ps.PutBlockBatch(ctx, entries); err != nil {
			t.Fatal(err)
		}
	}
	move := func(name string, ref, prev *block.BlockRef) {
		t.Helper()
		if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: name, Ref: ref, Previous: prev}}); err != nil {
			t.Fatal(err)
		}
	}
	readable := func(when string, want bool, names ...string) {
		t.Helper()
		for _, name := range names {
			_, found, err := ps.GetBlock(ctx, tr.ref(name))
			if err != nil || found != want {
				t.Fatalf("%s: block %s found=%v err=%v, want %v", when, name, found, err, want)
			}
		}
	}

	// S lands under its own root before the pin, so it is a stored child of
	// the kept World R.
	tr.add(t, "S")
	put("S")
	move("pin-old", tr.ref("S"), nil)
	tr.add(t, "C", "S")
	tr.add(t, "R", "C")
	put("C", "R")
	release, err := ps.PinRoot(ctx, tr.ref("R"))
	if err != nil {
		t.Fatal(err)
	}

	// R lands, then both roots move off. Sweeps and a collection keep every
	// block the pin reaches.
	move("pin-land", tr.ref("R"), nil)
	move("pin-land", nil, tr.ref("R"))
	move("pin-old", nil, tr.ref("S"))
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	readable("pinned before its landing", true, "R", "C", "S")

	// A pin on R2 after a first pin kept the stored R2 in memory holds the
	// stored tree once the first pin ends and the root moves on.
	tr.add(t, "C2", "S")
	tr.add(t, "R2", "C2")
	put("C2", "R2")
	first, err := ps.PinRoot(ctx, tr.ref("R2"))
	if err != nil {
		t.Fatal(err)
	}
	move("pin-land2", tr.ref("R2"), nil)
	second, err := ps.PinRoot(ctx, tr.ref("R2"))
	if err != nil {
		t.Fatal(err)
	}
	first()
	move("pin-land2", nil, tr.ref("R2"))
	ps.Sweep(nil, ps.SweepMark())
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	readable("pinned after its landing", true, "R2", "C2", "S")

	// A pin on a kept World R3 that never lands holds the stored child S3
	// after the only root on S3 moves off it.
	tr.add(t, "S3")
	put("S3")
	move("pin-old3", tr.ref("S3"), nil)
	tr.add(t, "R3", "S3")
	put("R3")
	third, err := ps.PinRoot(ctx, tr.ref("R3"))
	if err != nil {
		t.Fatal(err)
	}
	move("pin-old3", nil, tr.ref("S3"))
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	readable("pinned and never landed", true, "R3", "S3")

	// C4 lands under its own root while a pin keeps it in memory, so it stays
	// kept and marked stored. A pin on the kept R4 over C4 holds C4 in the
	// Volume once that pin ends and the root moves off.
	tr.add(t, "C4")
	put("C4")
	pinC4, err := ps.PinRoot(ctx, tr.ref("C4"))
	if err != nil {
		t.Fatal(err)
	}
	move("pin-c4", tr.ref("C4"), nil)
	tr.add(t, "R4", "C4")
	put("R4")
	fourth, err := ps.PinRoot(ctx, tr.ref("R4"))
	if err != nil {
		t.Fatal(err)
	}
	pinC4()
	move("pin-c4", nil, tr.ref("C4"))
	f.collect(t)
	if !f.stored(t, tr.ref("C4")) {
		t.Fatal("a landed kept child of a pinned World was freed from the Volume")
	}

	// Once the pins end, a sweep and a collection free every World.
	release()
	second()
	third()
	fourth()
	ps.Sweep(nil, ps.SweepMark())
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	readable("after the pins end", false, "R", "C", "R2", "C2", "S", "R3", "S3", "R4", "C4")
}

// afterRoots runs after, when set, once each root move it passes on returns,
// fails each pin with pinErr, when set, and holds each stage open on gate,
// when set.
type afterRoots struct {
	leasedStore
	// after runs once the next root moves return.
	after func()
	// pinErr, when set, fails each PinRoot.
	pinErr error
	// opening, when gate is set, receives once each OpenStage begins.
	opening chan struct{}
	// gate, when set, holds each OpenStage until it closes or the opener's
	// context ends.
	gate chan struct{}
}

// OpenStage waits for gate, when set, then opens the stage.
func (a *afterRoots) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	if a.gate != nil {
		a.opening <- struct{}{}
		select {
		case <-a.gate:
		case <-ctx.Done():
			return nil, nil, context.Cause(ctx)
		}
	}
	return a.leasedStore.OpenStage(ctx)
}

// doneWatch closes waiting the first time a caller asks for its Done
// channel, as a pin sharing another does once it waits for it.
type doneWatch struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

// Done notes the wait and returns the context's Done channel.
func (d *doneWatch) Done() <-chan struct{} {
	d.once.Do(func() { close(d.waiting) })
	return d.Context.Done()
}

// SetRoots moves the roots, then runs after.
func (a *afterRoots) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	err := a.leasedStore.SetRoots(ctx, entries, roots)
	if a.after != nil {
		a.after()
	}
	return err
}

// PinRoot fails with pinErr when set, or pins the root.
func (a *afterRoots) PinRoot(ctx context.Context, ref *block.BlockRef) (func(), error) {
	if a.pinErr != nil {
		return nil, a.pinErr
	}
	return a.leasedStore.PinRoot(ctx, ref)
}

// TestPendingStorePinRacesLanding tries to make a landing forget a kept block
// that a pin taken while the landing drops its tree reaches: R, never landed,
// references C, which lands at the end of a large tree under L. The pin on R
// arrives once the landing's root move returned, while the landing forgets
// the tree slice by slice, so whichever slice holds C, R's pin must keep C
// readable after L moves off and the Volume collects.
func TestPendingStorePinRacesLanding(t *testing.T) {
	f := newVolumeFixture(t)
	ctx := t.Context()
	hooked := &afterRoots{leasedStore: f.store.(leasedStore)}
	ps := block.NewPendingStore(hooked, 64<<20)
	tr := pendingTree{}

	// Build a chain of many blocks, then L over it and C, and R over C.
	const n = 20000
	entries := make([]*block.PutBatchEntry, 0, n+3)
	var prev []string
	for i := range n {
		name := "B" + strconv.Itoa(i)
		entries = append(entries, tr.add(t, name, prev...))
		prev = []string{name}
	}
	entries = append(entries, tr.add(t, "C"), tr.add(t, "L", prev[0], "C"), tr.add(t, "R", "C"))
	if _, err := ps.PutBlockBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}

	// Land L, pinning R once the move returns.
	pinned := make(chan error, 1)
	var release func()
	hooked.after = func() {
		hooked.after = nil
		go func() {
			var err error
			release, err = ps.PinRoot(ctx, tr.ref("R"))
			pinned <- err
		}()
	}
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "race", Ref: tr.ref("L")}}); err != nil {
		t.Fatal(err)
	}
	if err := <-pinned; err != nil {
		t.Fatal(err)
	}
	defer release()

	// Move L off and collect. The pin still reads C.
	if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "race", Previous: tr.ref("L")}}); err != nil {
		t.Fatal(err)
	}
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	for _, name := range []string{"R", "C"} {
		if _, found, err := ps.GetBlock(ctx, tr.ref(name)); err != nil || !found {
			t.Fatalf("pinned block %s found=%v err=%v", name, found, err)
		}
	}

	// A pin on R2 over C2 over the stored S2 holds its stage open while R2
	// lands under the root "land". Once the pin returns and every root moves
	// off, the Volume itself still holds R2 and C2, as another store over
	// the bucket reads them, and S2.
	move := func(name string, ref, prev *block.BlockRef) {
		t.Helper()
		if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: name, Ref: ref, Previous: prev}}); err != nil {
			t.Fatal(err)
		}
	}
	entries = []*block.PutBatchEntry{tr.add(t, "S2")}
	if _, err := ps.PutBlockBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}
	move("base", tr.ref("S2"), nil)
	entries = []*block.PutBatchEntry{tr.add(t, "C2", "S2"), tr.add(t, "R2", "C2")}
	if _, err := ps.PutBlockBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}
	hooked.opening, hooked.gate = make(chan struct{}, 1), make(chan struct{})
	var release2 func()
	go func() {
		var err error
		release2, err = ps.PinRoot(ctx, tr.ref("R2"))
		pinned <- err
	}()
	<-hooked.opening
	move("land", tr.ref("R2"), nil)
	close(hooked.gate)
	if err := <-pinned; err != nil {
		t.Fatal(err)
	}
	defer release2()
	hooked.opening, hooked.gate = nil, nil
	move("land", nil, tr.ref("R2"))
	move("base", nil, tr.ref("S2"))
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	for _, name := range []string{"R2", "C2", "S2"} {
		if !f.stored(t, tr.ref(name)) {
			t.Fatalf("pinned block %s was freed from the Volume while the pin lives", name)
		}
	}

	// A pin on R3 over C3 over the stored S3 holds its stage open while R3
	// lands under "land", "land" moves off and a collection frees R3 and C3
	// from the Volume. The pin's late move finds no R3 to pin, so it stays in
	// memory and still reads the whole tree once every root moves off.
	entries = []*block.PutBatchEntry{tr.add(t, "S3")}
	if _, err := ps.PutBlockBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}
	move("base", tr.ref("S3"), nil)
	entries = []*block.PutBatchEntry{tr.add(t, "C3", "S3"), tr.add(t, "R3", "C3")}
	if _, err := ps.PutBlockBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}
	hooked.opening, hooked.gate = make(chan struct{}, 1), make(chan struct{})
	var release3 func()
	go func() {
		var err error
		release3, err = ps.PinRoot(ctx, tr.ref("R3"))
		pinned <- err
	}()
	<-hooked.opening
	move("land", tr.ref("R3"), nil)
	move("land", nil, tr.ref("R3"))
	f.collect(t)

	// Let the stage open and check the pin, then move S3's root off.
	close(hooked.gate)
	if err := <-pinned; err != nil {
		t.Fatalf("a pin whose landed root a collection freed failed: %v", err)
	}
	defer release3()
	hooked.opening, hooked.gate = nil, nil
	move("base", nil, tr.ref("S3"))
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	for _, name := range []string{"R3", "C3", "S3"} {
		if _, found, err := ps.GetBlock(ctx, tr.ref(name)); err != nil || !found {
			t.Fatalf("pinned block %s found=%v err=%v", name, found, err)
		}
	}
}

// TestPendingStorePinFailsOnInnerError tries to make a pin on a kept World a
// landing stored succeed without holding its stored child when the inner
// store's pin fails for a reason other than a missing block: PinRoot must
// return the failure, or else hold every block the World reaches through the
// root moves and the collection that follow.
func TestPendingStorePinFailsOnInnerError(t *testing.T) {
	f := newVolumeFixture(t)
	ctx := t.Context()
	hooked := &afterRoots{leasedStore: f.store.(leasedStore)}
	ps := block.NewPendingStore(hooked, 1<<20)
	ps.SetKeepStagedMaxBytes(1 << 20)
	tr := pendingTree{}
	move := func(name string, ref, prev *block.BlockRef) {
		t.Helper()
		if err := ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: name, Ref: ref, Previous: prev}}); err != nil {
			t.Fatal(err)
		}
	}

	// S is stored under its own root. R over S is kept by a stage and lands,
	// so it stays in memory marked stored.
	tr.add(t, "S")
	if _, err := ps.PutBlockBatch(ctx, []*block.PutBatchEntry{tr["S"]}); err != nil {
		t.Fatal(err)
	}
	move("base", tr.ref("S"), nil)
	stage, releaseStage, err := ps.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseStage()
	tr.add(t, "R", "S")
	if _, err := stage.PutBlockBatch(ctx, []*block.PutBatchEntry{tr["R"]}); err != nil {
		t.Fatal(err)
	}
	move("land", tr.ref("R"), nil)

	// A pin on the kept R2 over S shares a first pin whose context ends
	// while its stage opens. The sharer's context is live, so its pin
	// succeeds.
	tr.add(t, "R2", "S")
	if _, err := ps.PutBlockBatch(ctx, []*block.PutBatchEntry{tr["R2"]}); err != nil {
		t.Fatal(err)
	}
	hooked.opening, hooked.gate = make(chan struct{}, 2), make(chan struct{})
	firstCtx, cancelFirst := context.WithCancel(ctx)
	firstErr := make(chan error, 1)
	go func() {
		release, err := ps.PinRoot(firstCtx, tr.ref("R2"))
		if release != nil {
			release()
		}
		firstErr <- err
	}()
	<-hooked.opening
	sharer := &doneWatch{Context: ctx, waiting: make(chan struct{})}
	sharerErr := make(chan error, 1)
	var releaseSharer func()
	go func() {
		var err error
		releaseSharer, err = ps.PinRoot(sharer, tr.ref("R2"))
		sharerErr <- err
	}()
	<-sharer.waiting
	cancelFirst()
	if err := <-firstErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled first pin returned %v", err)
	}
	close(hooked.gate)
	if err := <-sharerErr; err != nil {
		t.Fatalf("a pin sharing a cancelled one failed with %v", err)
	}
	releaseSharer()
	hooked.opening, hooked.gate = nil, nil

	// Pin R while the inner store's pins fail with an unavailable store.
	hooked.pinErr = block.ErrUnavailable
	release, err := ps.PinRoot(ctx, tr.ref("R"))
	hooked.pinErr = nil
	if err != nil {
		if !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("pin failed with %v, want the inner store's failure", err)
		}
		return
	}
	defer release()

	// A pin that succeeded holds R's tree after every other holder lets go.
	releaseStage()
	move("land", nil, tr.ref("R"))
	move("base", nil, tr.ref("S"))
	ps.Sweep(nil, ps.SweepMark())
	f.collect(t)
	for _, name := range []string{"R", "S"} {
		if _, found, err := ps.GetBlock(ctx, tr.ref(name)); err != nil || !found {
			t.Fatalf("pinned block %s found=%v err=%v", name, found, err)
		}
	}
}

// TestPendingStoreSpillStages tries to make a root move through a second
// PendingStore over the same bucket reference a block that only the first
// one's keeping stage holds in memory, as a writer does that holds a stage of
// one Space run's engine and commits through the next run's: once the first
// store's owner spills its stages, the move must land, a put through the
// stage after the spill must be stored with it, and a collection after the
// stage's release must free none of the tree the root holds.
func TestPendingStoreSpillStages(t *testing.T) {
	f := newVolumeFixture(t)
	ctx := t.Context()
	tr := pendingTree{}
	first := block.NewPendingStore(f.store, 1<<20)
	first.SetKeepStagedMaxBytes(1 << 20)

	// A writer builds C and R through a keeping stage of the first store.
	stage, release, err := first.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tr.add(t, "C")
	tr.add(t, "R", "C")
	if _, err := stage.PutBlockBatch(ctx, []*block.PutBatchEntry{tr["C"], tr["R"]}); err != nil {
		t.Fatal(err)
	}

	// Its owner ends, then the writer adds D through the same stage.
	if err := first.SpillStages(ctx); err != nil {
		t.Fatal(err)
	}
	tr.add(t, "D", "R")
	if _, err := stage.PutBlockBatch(ctx, []*block.PutBatchEntry{tr["D"]}); err != nil {
		t.Fatal(err)
	}

	// The writer moves a root onto D through a second store, then releases
	// its stage. The collection keeps the whole tree.
	second := block.NewPendingStore(f.store, 1<<20)
	if err := second.SetRoots(ctx, nil, []block.NamedRoot{{Name: "spill", Ref: tr.ref("D")}}); err != nil {
		t.Fatalf("move through the second store: %v", err)
	}
	release()
	f.collect(t)
	for _, name := range []string{"C", "R", "D"} {
		if !f.stored(t, tr.ref(name)) {
			t.Fatalf("block %s under the moved root was not stored", name)
		}
	}

	// An Engine that fails to open, as on a head with missing blocks, spills
	// nothing, so the authority its owner retries the open on still keeps
	// staged writes.
	authority := f.authority()
	tr.add(t, "M")
	missing := f.base.Clone()
	defer missing.Release()
	missing.SetRootRef(tr.ref("M"))
	if _, err := NewEngine(ctx, f.le, missing, world_mock.LookupMockOp, authority, false); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("engine open on a missing head returned %v, want not found", err)
	}
	kept, releaseKept, err := authority.PendingStore().OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseKept()
	if _, err := kept.PutBlockBatch(ctx, []*block.PutBatchEntry{tr.add(t, "K")}); err != nil {
		t.Fatal(err)
	}
	if _, ok := authority.PendingStore().Unflushed(tr.ref("K")); !ok {
		t.Fatal("the authority stopped keeping staged writes after an Engine failed to open")
	}
}

// TestPendingStoreKeepsHeldRefs tries to make a PendingStore lose a kept block
// that a parent reaches only through its held refs, as an ObjectRef into
// another bucket holds its root: a root move onto the parent must store the
// child and a sweep from the parent must keep it, and a keeping stage's Sync
// must store every kept block written through it before it returns. The
// Volume runs with frees off, so it neither refuses nor frees a block held
// only by a held ref and the checks see the PendingStore alone.
func TestPendingStoreKeepsHeldRefs(t *testing.T) {
	ctx := t.Context()
	vol, err := volume_kvtx.NewVolume(ctx, "test/pending-held-refs", store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = vol.Close() }()
	ps := block.NewPendingStore(vol, 1<<20)
	tr := pendingTree{}

	// holder builds a block that holds child by a held ref, not a ref.
	holder := func(name, child string) *block.PutBatchEntry {
		t.Helper()
		data := []byte("pending holder " + name + tr.ref(child).MarshalString())
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		e := &block.PutBatchEntry{
			Ref:       ref,
			Data:      data,
			HeldRefs:  []*block.BlockRef{tr.ref(child)},
			RefsKnown: true,
		}
		tr[name] = e
		return e
	}
	// durable checks that the Volume holds each block and its bytes read back.
	durable := func(when string, names ...string) {
		t.Helper()
		for _, name := range names {
			data, found, err := vol.GetBlock(ctx, tr.ref(name))
			if err != nil || !found {
				t.Fatalf("%s: Volume lost kept block %s: found=%v err=%v", when, name, found, err)
			}
			if string(data) != string(tr[name].Data) {
				t.Fatalf("%s: block %s read back other bytes", when, name)
			}
		}
	}

	// A root move onto a kept parent stores the kept child it holds, and a
	// sweep from the parent keeps it.
	child := tr.add(t, "HC")
	parent := holder("HP", "HC")
	if _, err := ps.PutBlockBatch(ctx, []*block.PutBatchEntry{child, parent}); err != nil {
		t.Fatal(err)
	}
	err = ps.SetRoots(ctx, nil, []block.NamedRoot{{Name: "pending-held-ref", Ref: tr.ref("HP")}})
	if err != nil {
		t.Fatal(err)
	}
	ps.Sweep([]*block.BlockRef{tr.ref("HP")}, ps.SweepMark())
	durable("after SetRoots and Sweep", "HP", "HC")

	// A keeping stage's Sync stores every kept block written through it,
	// including one only a held ref reaches, before it returns.
	ps.SetKeepStaged(true)
	stage, release, err := ps.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tr.add(t, "SL")
	tr.add(t, "SC", "SL")
	holder("SP", "SC")
	entries := []*block.PutBatchEntry{tr["SL"], tr["SC"], tr["SP"]}
	if _, err := stage.PutBlockBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}
	if found, err := vol.GetBlockExists(ctx, tr.ref("SP")); err != nil || found {
		t.Fatalf("a keeping stage stored its put at once: found=%v err=%v", found, err)
	}
	syncer, ok := stage.(interface {
		Sync(context.Context) (bool, error)
	})
	if !ok {
		t.Fatalf("stage %T has no Sync", stage)
	}
	if _, err := syncer.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	durable("after stage Sync", "SL", "SC", "SP")
}

// TestPendingStoreConcurrentSpill tries to make a capped keeping stage lose
// itself, a block or its overflow. Each round opens a stage whose 600-byte cap
// a build outgrows, puts 32 leaves over a stored base as 16 concurrent
// batches, then 4 concurrent mids and a top, and releases the stage without
// landing a root, then sweeps and collects. Kept puts that race the first
// spill store their kept trees at once, concurrently, so the trees they send
// the Volume stage must be disjoint: two batches that both release one root
// the stage holds lose the stage, and every later put fails. An overflow
// stage, which has no cap, keeps a put again once a sweep frees the memory
// its overflow had filled.
func TestPendingStoreConcurrentSpill(t *testing.T) {
	f := newVolumeFixture(t)
	ctx := t.Context()
	tr := pendingTree{}

	// Root a base block every leaf references.
	base := block.NewPendingStore(f.store, 1<<20)
	if _, err := base.PutBlockBatch(ctx, []*block.PutBatchEntry{tr.add(t, "S")}); err != nil {
		t.Fatal(err)
	}
	if err := base.SetRoots(ctx, nil, []block.NamedRoot{{Name: "concurrent-spill-base", Ref: tr.ref("S")}}); err != nil {
		t.Fatal(err)
	}

	// putAll puts each batch through stage concurrently.
	putAll := func(stage block.StoreOps, batches [][]*block.PutBatchEntry) error {
		errs := make(chan error, len(batches))
		var wg sync.WaitGroup
		for _, batch := range batches {
			wg.Go(func() {
				_, err := stage.PutBlockBatch(ctx, batch)
				errs <- err
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				return err
			}
		}
		return nil
	}

	ps := block.NewPendingStore(f.store, 1<<20)
	ps.SetKeepStagedMaxBytes(600)
	for round := range 100 {
		// Build the round's tree: 32 leaves, 4 mids of 8, and a top.
		name := func(kind string, i int) string {
			return "r" + strconv.Itoa(round) + "-" + kind + strconv.Itoa(i)
		}
		leaves := make([][]*block.PutBatchEntry, 16)
		for i := range 32 {
			leaves[i/2] = append(leaves[i/2], tr.add(t, name("L", i), "S"))
		}
		mids := make([][]*block.PutBatchEntry, 4)
		var midNames []string
		for m := range 4 {
			var children []string
			for i := m * 8; i < (m+1)*8; i++ {
				children = append(children, name("L", i))
			}
			mids[m] = []*block.PutBatchEntry{tr.add(t, name("M", m), children...)}
			midNames = append(midNames, name("M", m))
		}
		top := tr.add(t, name("T", 0), midNames...)

		// Put them in three waves through one stage, then drop the stage.
		stage, release, err := ps.OpenStage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for wave, batches := range [][][]*block.PutBatchEntry{leaves, mids, {{top}}} {
			if err := putAll(stage, batches); err != nil {
				release()
				t.Fatalf("round %d wave %d: %v", round, wave, err)
			}
		}
		release()
		ps.Sweep(nil, ps.SweepMark())
		f.collect(t)
		if !f.stored(t, tr.ref("S")) {
			t.Fatalf("round %d: collection freed the rooted base", round)
		}
	}

	// An overflow stage stores a put past the store's bound, then keeps a
	// small put once a sweep frees the memory.
	small := block.NewPendingStore(f.store, 256)
	overflow := small.OpenOverflowStage()
	defer overflow.Release()
	bigData := make([]byte, 300)
	bigRef, err := block.BuildBlockRef(bigData, nil)
	if err != nil {
		t.Fatal(err)
	}
	big := &block.PutBatchEntry{Ref: bigRef, Data: bigData, RefsKnown: true}
	if _, err := overflow.PutBlockBatch(ctx, []*block.PutBatchEntry{big}); err != nil {
		t.Fatal(err)
	}
	if !overflow.Stored() {
		t.Fatal("a put past the bound stayed in memory")
	}
	small.Sweep(nil, small.SweepMark())
	if _, err := overflow.PutBlockBatch(ctx, []*block.PutBatchEntry{tr.add(t, "after-sweep")}); err != nil {
		t.Fatal(err)
	}
	if _, ok := small.Unflushed(tr.ref("after-sweep")); !ok {
		t.Fatal("an overflow stage spilled a small put after its sweep")
	}
}
