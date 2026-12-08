package block_gc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// heldTestStore wraps an in-memory kvtx.Store as a format 13 block_gc.Store.
type heldTestStore struct {
	kv     *store_inmem.Store
	prefix []byte
}

func newHeldTestStore() *heldTestStore {
	return &heldTestStore{kv: store_inmem.NewStore(), prefix: []byte("gc/")}
}

func (s *heldTestStore) View(ctx context.Context, fn func(*Records) error) error {
	tx, err := s.kv.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	rec := NewRecords(tx, s.prefix)
	rec.SetHeldFormat(true)
	return fn(rec)
}

func (s *heldTestStore) ViewBlocks(ctx context.Context, fn func(*Records, block.StoreOps) error) error {
	tx, err := s.kv.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	rec := NewRecords(tx, s.prefix)
	rec.SetHeldFormat(true)
	blocks := block_store_kvtx.NewKVTxBlock(store_kvkey.NewDefaultKVKey(), kvtx.NewTxStore(tx), 0)
	return fn(rec, blocks)
}

func (s *heldTestStore) Update(ctx context.Context, fn func(*Records, block.StoreOps) error) error {
	tx, err := s.kv.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	rec := NewRecords(tx, s.prefix)
	rec.SetHeldFormat(true)
	blocks := block_store_kvtx.NewKVTxBlock(store_kvkey.NewDefaultKVKey(), kvtx.NewTxStore(tx), 0)
	if err := fn(rec, blocks); err != nil {
		tx.Discard()
		return err
	}
	return tx.Commit(ctx)
}

func (s *heldTestStore) Upkeep(ctx context.Context, fn func(*Records, block.StoreOps) error) error {
	return s.Update(ctx, fn)
}

func testRef(t *testing.T, label string) *block.BlockRef {
	t.Helper()
	ref, err := block.BuildBlockRef([]byte("held-test-"+label), nil)
	if err != nil {
		t.Fatalf("build ref %s: %v", label, err)
	}
	return ref
}

// TestPutAndGetEdgesRoundTrip verifies that PutEdges writes listMarkHeld and
// kindHeld on format 13 stores, GetEdges splits Walk and Held cleanly, and
// listKeys strips the 4-byte held mark for all existing callers.
func TestPutAndGetEdgesRoundTrip(t *testing.T) {
	ctx := t.Context()
	st := newHeldTestStore()
	parent := testRef(t, "parent")
	walkA := testRef(t, "walk-a")
	heldB := testRef(t, "held-b")
	bothC := testRef(t, "both-c")

	// Write Walk={walkA, bothC} and Held={heldB, bothC}; bothC must stay Walk.
	err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		return rec.PutEdges(ctx, parent, []*block.BlockRef{walkA, bothC}, []*block.BlockRef{heldB, bothC})
	})
	if err != nil {
		t.Fatalf("PutEdges: %v", err)
	}

	// Verify GetEdges returns All={walkA, heldB, bothC}, Walk={walkA, bothC}, Held={heldB}.
	err = st.View(ctx, func(rec *Records) error {
		ch, found, err := rec.GetEdges(ctx, parent)
		if err != nil || !found {
			t.Fatalf("GetEdges: found=%v err=%v", found, err)
		}
		if len(ch.All) != 3 || len(ch.Walk) != 2 || len(ch.Held) != 1 {
			t.Fatalf("unexpected split: all=%d walk=%d held=%d", len(ch.All), len(ch.Walk), len(ch.Held))
		}
		if !bytes.Equal(BlockKey(ch.Held[0]), BlockKey(heldB)) {
			t.Fatalf("Held[0] = %v, want %v", ch.Held[0], heldB)
		}

		// Verify standard GetChildren still reads the full union list.
		all, found, err := rec.GetChildren(ctx, parent)
		if err != nil || !found || len(all) != 3 {
			t.Fatalf("GetChildren: found=%v len=%d err=%v", found, len(all), err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestHoldEdgesAndSingleTxWriteOff verifies holdEdges classification (Missing,
// Foreign, peer-held, pending + hole namer), RecoverPending, OwePass, single-
// transaction WriteOffHoles, and HeldDowngrade.
func TestHoldEdgesAndSingleTxWriteOff(t *testing.T) {
	ctx := t.Context()
	st := newHeldTestStore()
	parent := testRef(t, "p")
	missingWalk := testRef(t, "missing-walk")
	foreignRef := testRef(t, "foreign-root")
	peerRef := testRef(t, "peer-child")
	pendingRef := testRef(t, "pending-child")

	// Initialize format 13 state at Open with OpenEpoch = 1.
	err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		return rec.SetState(ctx, &LivenessState{
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			OpenEpoch:                  1,
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	// Undeclared absent walk child must return Missing and write nothing.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		ups, missing, err := rec.holdEdges(ctx, blocks, state, BlockKey(parent), nil, []EdgeIntent{
			{Key: BlockKey(missingWalk), Absent: AbsentMissing},
			{Key: BlockKey(foreignRef), HeldOnly: true},
		})
		if err != nil {
			return err
		}
		if len(ups) != 0 || len(missing) != 1 || !bytes.Equal(missing[0], BlockKey(missingWalk)) {
			t.Fatalf("expected Missing=[missingWalk], got ups=%d missing=%d", len(ups), len(missing))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Declared Foreign, peer-held, and pending edges commit cleanly.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		if err := rec.PutEdges(ctx, parent, []*block.BlockRef{peerRef, pendingRef}, []*block.BlockRef{foreignRef}); err != nil {
			return err
		}
		ups, missing, err := rec.holdEdges(ctx, blocks, state, BlockKey(parent), nil, []EdgeIntent{
			{Key: BlockKey(foreignRef), HeldOnly: true},
			{Key: BlockKey(peerRef), Absent: AbsentPeer},
			{Key: BlockKey(pendingRef), Absent: AbsentPending},
			{Key: BlockKey(pendingRef), Absent: AbsentPending}, // duplicate edge: 2 ups, 1 state transition
		})
		if err != nil || len(missing) != 0 {
			t.Fatalf("holdEdges: missing=%d err=%v", len(missing), err)
		}
		if len(ups) != 4 {
			t.Fatalf("expected 4 ups (including duplicate edge), got %d", len(ups))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate restart (OpenEpoch = 2) and run RecoverPending: pendingRef becomes holeRecovered.
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		state.OpenEpoch = 2
		return rec.SetState(ctx, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	recRes, err := RecoverPending(ctx, st)
	if err != nil || recRes.Recovered != 1 {
		t.Fatalf("RecoverPending: res=%+v err=%v", recRes, err)
	}

	// WriteOffHoles must refuse before OwePass sets HeldUpgrade.Done.
	_, err = WriteOffHoles(ctx, st, []*block.BlockRef{pendingRef})
	if !errors.Is(err, ErrHeldUpgradeIncomplete) {
		t.Fatalf("expected ErrHeldUpgradeIncomplete before OwePass, got %v", err)
	}

	// Run OwePass to completion.
	oweRes, err := RunOwePass(ctx, st)
	if err != nil || !oweRes.Done {
		t.Fatalf("RunOwePass: res=%+v err=%v", oweRes, err)
	}

	// Single-tx WriteOffHoles must refuse while marked parent still names pendingRef.
	_, err = WriteOffHoles(ctx, st, []*block.BlockRef{pendingRef})
	if !errors.Is(err, ErrHoleOwed) {
		t.Fatalf("expected ErrHoleOwed while marked parent names recovered hole, got %v", err)
	}

	// Delete parent's list; now single-tx WriteOffHoles must succeed and clean stale namer.
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		return rec.deleteChildrenAndHeld(ctx, BlockKey(parent))
	})
	if err != nil {
		t.Fatal(err)
	}
	woRes, err := WriteOffHoles(ctx, st, []*block.BlockRef{pendingRef})
	if err != nil || woRes.WrittenOff != 1 {
		t.Fatalf("WriteOffHoles after parent deletion: res=%+v err=%v", woRes, err)
	}

	// Run HeldDowngrade and confirm all format 13 records are gone.
	var stamped12 bool
	dgRes, err := HeldDowngrade(ctx, st, func(ctx context.Context, rec *Records) error {
		stamped12 = true
		return nil
	})
	if err != nil || !stamped12 {
		t.Fatalf("HeldDowngrade: res=%+v stamped=%v err=%v", dgRes, stamped12, err)
	}
	if dgRes.DeletedRecords == 0 {
		t.Fatalf("expected HeldDowngrade to delete format 13 records, got %+v", dgRes)
	}
}

// TestRevokeRipeUnowedCancelledByNewNamer verifies that a queued format 13
// netting-floor revocation is cancelled when a new namer lands before the free
// slice runs, and that an uncancelled revocation revokes the Foreign record.
func TestRevokeRipeUnowedCancelledByNewNamer(t *testing.T) {
	// Set up a format 13 store with a Foreign child and a queued revocation.
	ctx := t.Context()
	st := newHeldTestStore()
	parent1, err := block.BuildBlockRef([]byte("rev-parent-1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	parent2, err := block.BuildBlockRef([]byte("rev-parent-2"), nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := block.BuildBlockRef([]byte("rev-foreign"), nil)
	if err != nil {
		t.Fatal(err)
	}
	fkey := BlockKey(foreign)

	// Hold foreign via parent1, then write a revocation record at ripe=5.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		state := &LivenessState{
			Generation: Generation_GENERATION_SETTLED,
			OpenEpoch:  1,
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		_, missing, err := rec.holdEdges(ctx, blocks, state, BlockKey(parent1), nil, []EdgeIntent{
			{Key: fkey, HeldOnly: true},
		})
		if err != nil || len(missing) != 0 {
			t.Fatalf("holdEdges(parent1): missing=%d err=%v", len(missing), err)
		}
		if err := rec.tx.Set(ctx, rec.key(kindCount, fkey), revokeRecord(5)); err != nil {
			return err
		}
		return rec.enqueue(ctx, 5, fkey)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Land parent2 naming foreign: holdEdges must cancel the revocation record
	// and queue entry so revokeRipeUnowed(ripe=5) leaves kindForeign intact.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		_, missing, err := rec.holdEdges(ctx, blocks, state, BlockKey(parent2), nil, []EdgeIntent{
			{Key: fkey, HeldOnly: true},
		})
		if err != nil || len(missing) != 0 {
			t.Fatalf("holdEdges(parent2): missing=%d err=%v", len(missing), err)
		}
		if err := rec.revokeRipeUnowed(ctx, blocks, foreign, fkey, 5); err != nil {
			return err
		}
		hasForeign, err := rec.tx.Exists(ctx, rec.key(kindForeign, fkey))
		if err != nil || !hasForeign {
			t.Fatalf("expected kindForeign to survive after parent2 cancelled revocation, has=%v err=%v", hasForeign, err)
		}
		hasQueue, err := rec.tx.Exists(ctx, rec.queueKey(5, fkey))
		if err != nil || hasQueue {
			t.Fatalf("expected revocation queue entry deleted, has=%v err=%v", hasQueue, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// An uncancelled revocation at ripe=7 must delete kindForeign and kindCount.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		if err := rec.tx.Set(ctx, rec.key(kindCount, fkey), revokeRecord(7)); err != nil {
			return err
		}
		if err := rec.revokeRipeUnowed(ctx, blocks, foreign, fkey, 7); err != nil {
			return err
		}
		hasForeign, err := rec.tx.Exists(ctx, rec.key(kindForeign, fkey))
		if err != nil || hasForeign {
			t.Fatalf("expected kindForeign revoked at ripe=7, has=%v err=%v", hasForeign, err)
		}
		hasCount, err := rec.tx.Exists(ctx, rec.key(kindCount, fkey))
		if err != nil || hasCount {
			t.Fatalf("expected revocation count deleted, has=%v err=%v", hasCount, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestUnrefScanConvertsHeldOnlyFrontToForeign verifies that on a format 13
// store after HeldUpgrade.Done, an absent front entry whose only namer is a
// held-only edge (kindHeld) is converted to kindForeign and popped off the
// front so the generation flips and settles.
func TestUnrefScanConvertsHeldOnlyFrontToForeign(t *testing.T) {
	// Set up an adopted Open format 13 store with HeldUpgrade.Done=true.
	ctx := t.Context()
	st := newHeldTestStore()
	parent, err := block.BuildBlockRef([]byte("unref-held-parent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := block.BuildBlockRef([]byte("unref-held-foreign"), nil)
	if err != nil {
		t.Fatal(err)
	}
	fkey := BlockKey(foreign)

	// Store parent with a held-only edge to absent foreign, root parent, and
	// place foreign on the front (as a pre-stamp or demoted entry).
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			Frees:                      true,
			OpenEpoch:                  1,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if err := rec.PutEdges(ctx, parent, nil, []*block.BlockRef{foreign}); err != nil {
			return err
		}
		if err := rec.SetRoot(ctx, "b", "r", heldRootEntry(BlockKey(parent), "")); err != nil {
			return err
		}
		if err := rec.SetHolders(ctx, foreign, 2, 0); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindUnmarked), nil); err != nil {
			return err
		}
		return rec.addFront(ctx, fkey)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run the collector: reference scan must convert foreign to kindForeign
	// and let the generation flip and settle.
	col := NewCollector(st, CollectorOptions{
		Frees: true,
		Grace: time.Millisecond,
	})
	var converted uint64
	var settled bool
	for range 8 {
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		converted += res.ForeignConverted
		if res.Settled {
			settled = true
			break
		}
	}
	if converted != 1 || !settled {
		t.Fatalf("expected ForeignConverted=1 and Settled=true, got converted=%d settled=%v", converted, settled)
	}
	err = st.View(ctx, func(rec *Records) error {
		hasForeign, err := rec.tx.Exists(ctx, rec.key(kindForeign, fkey))
		if err != nil || !hasForeign {
			t.Fatalf("expected kindForeign set after conversion, has=%v err=%v", hasForeign, err)
		}
		hasFront, err := rec.tx.Exists(ctx, rec.key(kindFront, fkey))
		if err != nil || hasFront {
			t.Fatalf("expected kindFront deleted after conversion, has=%v err=%v", hasFront, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestUnrefScanMissedStillReportsFlipHold verifies that when settleUnreferenced
// finishes a cycle with missed candidates (u.missed == true, returning
// more == true while back in unrefIdle), settle still runs readFlipProof and
// flip so res.FlipHold reports FlipHoldFront instead of starving online front
// proving across repeated missed cycles.
func TestUnrefScanMissedStillReportsFlipHold(t *testing.T) {
	// Set up an adopted Open format 13 store with unrefCandidates+2 absent
	// front entries held by a walk edge so the first scan fills u.cands and
	// sets u.missed.
	ctx := t.Context()
	st := newHeldTestStore()
	parent, err := block.BuildBlockRef([]byte("unref-missed-parent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	total := unrefCandidates + 2
	children := make([]*block.BlockRef, total)
	for i := range total {
		ref, err := block.BuildBlockRef([]byte(fmt.Sprintf("unref-missed-child-%d", i)), nil)
		if err != nil {
			t.Fatal(err)
		}
		children[i] = ref
	}

	// Store parent with walk edges to every child and put every child on the
	// front so the first reference scan hits the candidate cap and sets missed.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			Frees:                      true,
			OpenEpoch:                  1,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if err := rec.PutEdges(ctx, parent, children, nil); err != nil {
			return err
		}
		if err := rec.SetRoot(ctx, "b", "r", heldRootEntry(BlockKey(parent), "")); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindUnmarked), nil); err != nil {
			return err
		}
		for _, ch := range children {
			if err := rec.SetHolders(ctx, ch, 1, 0); err != nil {
				return err
			}
			if err := rec.addFront(ctx, BlockKey(ch)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run passes until the first reference scan completes with missed
	// candidates; that pass must report both FlipHoldFront and More=true.
	col := NewCollector(st, CollectorOptions{
		Frees:  true,
		Grace:  time.Millisecond,
		Budget: 5 * time.Second,
	})
	var sawFrontHold bool
	for range 20 {
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if res.FlipHold == FlipHoldFront {
			if !res.More {
				t.Fatalf("expected More=true alongside FlipHoldFront on missed cycle")
			}
			sawFrontHold = true
			break
		}
	}
	if !sawFrontHold {
		t.Fatalf("expected FlipHoldFront when unrefScan finishes with missed candidates")
	}
}

// TestUnrefScanNotPreemptedByFrontWake verifies that once a reference scan is
// in progress (unref.phase != unrefIdle), a front wake (such as an unborn push)
// does not restart scanFront and starve settleUnreferenced from finishing.
func TestUnrefScanNotPreemptedByFrontWake(t *testing.T) {
	// Set up an adopted Open format 13 store with an absent front entry.
	ctx := t.Context()
	st := newHeldTestStore()
	parent, err := block.BuildBlockRef([]byte("unref-preempt-parent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := block.BuildBlockRef([]byte("unref-preempt-foreign"), nil)
	if err != nil {
		t.Fatal(err)
	}
	fkey := BlockKey(foreign)

	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			Frees:                      true,
			OpenEpoch:                  1,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if err := rec.PutEdges(ctx, parent, nil, []*block.BlockRef{foreign}); err != nil {
			return err
		}
		if err := rec.SetRoot(ctx, "b", "r", heldRootEntry(BlockKey(parent), "")); err != nil {
			return err
		}
		if err := rec.SetHolders(ctx, foreign, 2, 0); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindUnmarked), nil); err != nil {
			return err
		}
		return rec.addFront(ctx, fkey)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a reference scan already in progress while a front wake is set.
	col := NewCollector(st, CollectorOptions{
		Frees: true,
		Grace: time.Millisecond,
	})
	col.seeded = true
	col.frontIdle = true
	col.frontWoke = true
	col.unref.offer(fkey)
	col.unref.keys = [][]byte{fkey}
	col.unref.phase = unrefMarking
	col.unref.token = []byte("test-token")

	// Collect must finish the in-progress reference scan without scanning the
	// front first.
	res, err := col.Collect(ctx)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.FrontScanned != 0 {
		t.Fatalf("expected FrontScanned=0 while unrefScan is in progress, got %d", res.FrontScanned)
	}
	if res.ForeignConverted != 1 {
		t.Fatalf("expected ForeignConverted=1, got %d", res.ForeignConverted)
	}
}

var _ Store = (*heldTestStore)(nil)
var _ kvtx.Store = (*store_inmem.Store)(nil)
