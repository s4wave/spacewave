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

// TestMarkStoredHeldKeepsAbsentHeldForeign verifies that marking a copied
// parent with an absent HeldRefs child on format 13 keeps kindForeign and does
// not push the absent held-only child back onto kindFront.
func TestMarkStoredHeldKeepsAbsentHeldForeign(t *testing.T) {
	// Put parent as a copied entry with walk child w, then mark it from content
	// with absent held-only child h.
	ctx := t.Context()
	st := newHeldTestStore()
	parent, err := block.BuildBlockRef([]byte("mark-stored-held-parent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	walk, err := block.BuildBlockRef([]byte("mark-stored-held-walk"), nil)
	if err != nil {
		t.Fatal(err)
	}
	held, err := block.BuildBlockRef([]byte("mark-stored-held-foreign"), nil)
	if err != nil {
		t.Fatal(err)
	}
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
		if _, _, err := blocks.PutBlock(ctx, []byte("mark-stored-held-walk"), nil); err != nil {
			return err
		}
		if err := rec.PutChildren(ctx, walk, nil); err != nil {
			return err
		}
		if _, _, err := blocks.PutBlock(ctx, []byte("mark-stored-held-parent"), nil); err != nil {
			return err
		}
		return rec.putCopied(ctx, parent, []*block.BlockRef{walk})
	})
	if err != nil {
		t.Fatal(err)
	}

	// Land parent from content with HeldRefs=[held] on format 13.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		_, err := Land(ctx, rec, blocks, time.Now(), []*block.PutBatchEntry{{
			Ref:       parent,
			Data:      []byte("mark-stored-held-parent"),
			Refs:      []*block.BlockRef{walk},
			HeldRefs:  []*block.BlockRef{held},
			RefsKnown: true,
		}}, PutHold{}, BucketRoots{BucketID: "b"})
		return err
	})
	if err != nil {
		t.Fatalf("Land: %v", err)
	}

	// Absent held child must have kindForeign and stay off kindFront.
	err = st.View(ctx, func(rec *Records) error {
		hkey := BlockKey(held)
		hasForeign, err := rec.tx.Exists(ctx, rec.key(kindForeign, hkey))
		if err != nil || !hasForeign {
			t.Fatalf("expected kindForeign on absent held child, has=%v err=%v", hasForeign, err)
		}
		hasFront, err := rec.tx.Exists(ctx, rec.key(kindFront, hkey))
		if err != nil || hasFront {
			t.Fatalf("expected absent held child off kindFront, has=%v err=%v", hasFront, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestVerifyEdgesAsDemotesHeldAndWritesHoleNamer verifies that VerifyEdgesAs
// on format 13 records kindHeld with listMarkHeld (demoting an already-marked
// list), writes kindHoleNamer for recorded hole children, and lets unrefScan
// convert the demoted absent held-only child to kindForeign.
func TestVerifyEdgesAsDemotesHeldAndWritesHoleNamer(t *testing.T) {
	// Set up an Open format 13 store with a pre-format-13 marked parent naming
	// a recorded hole and an absent cross-bucket child on the front.
	ctx := t.Context()
	st := newHeldTestStore()
	parent, err := block.BuildBlockRef([]byte("demote-parent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	hole, err := block.BuildBlockRef([]byte("demote-hole"), nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := block.BuildBlockRef([]byte("demote-foreign"), nil)
	if err != nil {
		t.Fatal(err)
	}
	fkey, hkey, pkey := BlockKey(foreign), BlockKey(hole), BlockKey(parent)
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
		if err := rec.PutChildren(ctx, parent, []*block.BlockRef{hole, foreign}); err != nil {
			return err
		}
		if err := rec.SetRoot(ctx, "b", "r", heldRootEntry(pkey, "")); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindUnmarked, runComplete), listMark); err != nil {
			return err
		}
		if err := rec.addHole(ctx, hkey); err != nil {
			return err
		}
		if err := rec.SetHolders(ctx, foreign, 2, 0); err != nil {
			return err
		}
		return rec.addFront(ctx, fkey)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run Collector before VerifyEdgesAs so unrefScan caches foreign in held
	// and frontIdle becomes true, then demote and notify the same Collector.
	col := NewCollector(st, CollectorOptions{Frees: true, Grace: time.Millisecond})
	for range 10 {
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatalf("pre-demote Collect: %v", err)
		}
		if res.ForeignConverted != 0 {
			t.Fatalf("pre-demote ForeignConverted = %d, want 0", res.ForeignConverted)
		}
		if !res.More {
			break
		}
	}

	// VerifyEdgesAs demotes foreign to kindHeld and records kindHoleNamer for hole.
	rb, err := OpenListRebuild(ctx, st)
	if err != nil {
		t.Fatalf("OpenListRebuild: %v", err)
	}
	if err := rb.VerifyEdgesAs(ctx, parent, []*block.BlockRef{hole}, []*block.BlockRef{foreign}, nil, "test"); err != nil {
		t.Fatalf("VerifyEdgesAs: %v", err)
	}
	if _, err := rb.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	col.NoteHeldDemoted()
	err = st.View(ctx, func(rec *Records) error {
		edges, found, err := rec.GetEdges(ctx, parent)
		if err != nil || !found {
			t.Fatalf("GetEdges: found=%v err=%v", found, err)
		}
		if len(edges.Walk) != 1 || !edges.Walk[0].EqualsRef(hole) || len(edges.Held) != 1 || !edges.Held[0].EqualsRef(foreign) {
			t.Fatalf("GetEdges = %+v, want Walk=[hole] Held=[foreign]", edges)
		}
		hasNamer, err := rec.tx.Exists(ctx, rec.key(kindHoleNamer, hkey, pkey))
		if err != nil || !hasNamer {
			t.Fatalf("expected kindHoleNamer for hole, has=%v err=%v", hasNamer, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Re-run the same Collector: NoteHeldDemoted must invalidate unref.held
	// and wake frontIdle so foreign converts to kindForeign and pops.
	var converted uint64
	for range 10 {
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		converted += res.ForeignConverted
		if !res.More {
			break
		}
	}
	if converted != 1 {
		t.Fatalf("ForeignConverted = %d, want 1", converted)
	}

	// Promote foreign back out of kindHeld into Walk via VerifyEdgesAs and
	// verify kindHeld and kindForeign are both cleared.
	if err := rb.VerifyEdgesAs(ctx, parent, []*block.BlockRef{hole, foreign}, nil, nil, "test"); err != nil {
		t.Fatalf("promote VerifyEdgesAs: %v", err)
	}
	if _, err := rb.Flush(ctx); err != nil {
		t.Fatalf("promote Flush: %v", err)
	}
	err = st.View(ctx, func(rec *Records) error {
		edges, found, err := rec.GetEdges(ctx, parent)
		if err != nil || !found {
			t.Fatalf("GetEdges after promote: found=%v err=%v", found, err)
		}
		if len(edges.Walk) != 2 || len(edges.Held) != 0 {
			t.Fatalf("GetEdges after promote = %+v, want Walk=2 Held=0", edges)
		}
		hasForeign, err := rec.tx.Exists(ctx, rec.key(kindForeign, fkey))
		if err != nil || hasForeign {
			t.Fatalf("expected kindForeign cleared after promotion, has=%v err=%v", hasForeign, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify !listed VerifyEdgesAs revokes stale kindForeign/revocation on the
	// newly listed block, and gaining a child cancels its queued revocation.
	unlisted, err := block.BuildBlockRef([]byte("demote-unlisted"), nil)
	if err != nil {
		t.Fatal(err)
	}
	gained, err := block.BuildBlockRef([]byte("demote-gained"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ukey, gkey := BlockKey(unlisted), BlockKey(gained)
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		if err := rec.tx.Set(ctx, rec.key(kindForeign, ukey), nil); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindCount, ukey), revokeRecord(3)); err != nil {
			return err
		}
		if err := rec.enqueue(ctx, 3, ukey); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindForeign, gkey), nil); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindCount, gkey), revokeRecord(4)); err != nil {
			return err
		}
		return rec.enqueue(ctx, 4, gkey)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rb.VerifyEdgesAs(ctx, unlisted, []*block.BlockRef{gained}, nil, nil, "test"); err != nil {
		t.Fatalf("unlisted VerifyEdgesAs: %v", err)
	}
	if _, err := rb.Flush(ctx); err != nil {
		t.Fatalf("unlisted Flush: %v", err)
	}
	err = st.View(ctx, func(rec *Records) error {
		for _, check := range []struct {
			name string
			key  []byte
		}{
			{"unlisted kindForeign", rec.key(kindForeign, ukey)},
			{"unlisted revoke queue", rec.queueKey(3, ukey)},
			{"unlisted revoke count", rec.key(kindCount, ukey)},
			{"gained revoke queue", rec.queueKey(4, gkey)},
			{"gained revoke count", rec.key(kindCount, gkey)},
		} {
			has, err := rec.tx.Exists(ctx, check.key)
			if err != nil || has {
				t.Fatalf("%s still present: has=%v err=%v", check.name, has, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestUnrefForgetsHoleAndSweepsListless verifies that while a live parent
// (walk or held-only) holds a recorded hole or a listless stored block,
// unrefScan keeps both on the front and never converts either to kindForeign;
// once every parent is released, WriteOffHoles still refuses ErrHoleOwed
// while unrefScan forgets unreferenced holes and records listless stored
// blocks in kindUnmarked, and the flip + sweep deletes the orphaned bytes and
// settles.
func TestUnrefForgetsHoleAndSweepsListless(t *testing.T) {
	ctx := t.Context()
	st := newHeldTestStore()

	// Build parent blocks, two holes, and two listless stored blocks.
	parentBytes := []byte("unref-parent")
	parent, err := block.BuildBlockRef(parentBytes, nil)
	if err != nil {
		t.Fatal(err)
	}
	heldParentBytes := []byte("unref-held-parent")
	heldParent, err := block.BuildBlockRef(heldParentBytes, nil)
	if err != nil {
		t.Fatal(err)
	}
	hole, err := block.BuildBlockRef([]byte("unref-hole"), nil)
	if err != nil {
		t.Fatal(err)
	}
	woHole, err := block.BuildBlockRef([]byte("unref-writeoff-hole"), nil)
	if err != nil {
		t.Fatal(err)
	}
	listlessBytes := []byte("unref-listless-stored")
	listless, err := block.BuildBlockRef(listlessBytes, nil)
	if err != nil {
		t.Fatal(err)
	}
	heldListlessBytes := []byte("unref-held-listless-stored")
	heldListless, err := block.BuildBlockRef(heldListlessBytes, nil)
	if err != nil {
		t.Fatal(err)
	}

	pkey, hpkey := BlockKey(parent), BlockKey(heldParent)
	hkey, wokey := BlockKey(hole), BlockKey(woHole)
	lkey, hlkey := BlockKey(listless), BlockKey(heldListless)

	// Seed an adopted format 13 Open Volume with HeldUpgrade.Done and runComplete,
	// storing bytes for parents and listless blocks (leaving listless blocks without kindChildren).
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		if _, err := blocks.PutBlockBatch(ctx, []*block.PutBatchEntry{
			{Ref: parent, Data: parentBytes},
			{Ref: heldParent, Data: heldParentBytes},
			{Ref: listless, Data: listlessBytes},
			{Ref: heldListless, Data: heldListlessBytes},
		}); err != nil {
			return err
		}
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindUnmarked, runComplete), listMark); err != nil {
			return err
		}
		if err := rec.PutChildren(ctx, parent, []*block.BlockRef{hole, woHole, listless}); err != nil {
			return err
		}
		if err := rec.putHoleNamer(ctx, hkey, pkey); err != nil {
			return err
		}
		if err := rec.putHoleNamer(ctx, wokey, pkey); err != nil {
			return err
		}
		// heldParent names heldListless only via kindHeld.
		if err := rec.tx.Set(ctx, rec.key(kindHeld, hpkey), EncodeChildren([]*block.BlockRef{heldListless})); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindChildren, hpkey), append(bytes.Clone(listMarkHeld), EncodeChildren([]*block.BlockRef{heldListless})...)); err != nil {
			return err
		}
		if err := rec.SetRoot(ctx, "b", "r1", heldRootEntry(pkey, "")); err != nil {
			return err
		}
		if err := rec.SetRoot(ctx, "b", "r2", heldRootEntry(hpkey, "")); err != nil {
			return err
		}
		for _, k := range [][]byte{hkey, wokey} {
			if err := rec.addHole(ctx, k); err != nil {
				return err
			}
			if err := rec.addFront(ctx, k); err != nil {
				return err
			}
		}
		for _, k := range [][]byte{lkey, hlkey} {
			if err := rec.addFront(ctx, k); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// While both parents are live, Collect keeps all holes and listless blocks
	// on the front, writes no kindForeign, and WriteOffHoles refuses ErrHoleOwed.
	col := NewCollector(st, CollectorOptions{Frees: true, Grace: time.Millisecond})
	for range 10 {
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatalf("live Collect: %v", err)
		}
		if res.Flipped || res.ForeignConverted != 0 {
			t.Fatalf("live Collect unexpected flip=%v foreign=%d", res.Flipped, res.ForeignConverted)
		}
		if !res.More {
			break
		}
	}
	if _, err := WriteOffHoles(ctx, st, []*block.BlockRef{woHole}); !errors.Is(err, ErrHoleOwed) {
		t.Fatalf("live WriteOffHoles = %v, want ErrHoleOwed", err)
	}
	err = st.View(ctx, func(rec *Records) error {
		for _, k := range [][]byte{hkey, wokey, lkey, hlkey} {
			if has, err := rec.tx.Exists(ctx, rec.key(kindFront, k)); err != nil || !has {
				t.Fatalf("expected front kept while live: has=%v err=%v", has, err)
			}
			if has, err := rec.tx.Exists(ctx, rec.key(kindForeign, k)); err != nil || has {
				t.Fatalf("unexpected kindForeign for hole/listless: has=%v err=%v", has, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate parent parked and released (kindReleased) without deleting its
	// marked kindChildren yet: WriteOffHoles on woHole MUST STILL refuse
	// ErrHoleOwed (since holeWrittenOff permanently suppresses pushOwed even
	// if parent is revived), while unrefScan safely forgets both unreferenced
	// holes by deleting kindHole.
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		if err := rec.DeleteRoot(ctx, "b", "r1"); err != nil {
			return err
		}
		if err := rec.DeleteRoot(ctx, "b", "r2"); err != nil {
			return err
		}
		for _, pk := range [][]byte{pkey, hpkey} {
			pref, _, err := ParseBlockKey(pk)
			if err != nil {
				return err
			}
			if err := rec.SetHolders(ctx, pref, 0, 1); err != nil {
				return err
			}
			if err := rec.tx.Set(ctx, rec.releasedKey(1, pk), nil); err != nil {
				return err
			}
			if err := rec.tx.Set(ctx, rec.key(kindUnmarked, pk), nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteOffHoles(ctx, st, []*block.BlockRef{woHole}); !errors.Is(err, ErrHoleOwed) {
		t.Fatalf("WriteOffHoles with released marked parent = %v, want ErrHoleOwed", err)
	}

	// Now run a fresh Collector: unrefScan must forget both unreferenced holes
	// (deleting kindHole, kindHoleNamer, and kindFront), move listless and
	// heldListless into kindUnmarked, flip, sweep all orphaned bytes, and reach
	// GENERATION_SETTLED.
	col2 := NewCollector(st, CollectorOptions{Frees: true, Grace: time.Millisecond})
	var settled bool
	for range 20 {
		res, err := col2.Collect(ctx)
		if err != nil {
			t.Fatalf("settle Collect: %v", err)
		}
		if res.Settled {
			settled = true
		}
		if !res.More {
			break
		}
	}
	if !settled {
		t.Fatalf("expected generation to flip, sweep, and settle")
	}

	// Verify both holes were forgotten, listless bytes were deleted, and generation is Settled.
	err = st.View(ctx, func(rec *Records) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		if state.GetGeneration() != Generation_GENERATION_SETTLED {
			t.Fatalf("generation = %v, want GENERATION_SETTLED", state.GetGeneration())
		}
		for _, hk := range [][]byte{hkey, wokey} {
			if has, err := rec.tx.Exists(ctx, rec.key(kindHole, hk)); err != nil || has {
				t.Fatalf("expected unreferenced hole deleted: has=%v err=%v", has, err)
			}
			if has, err := rec.tx.Exists(ctx, rec.key(kindHoleNamer, hk, pkey)); err != nil || has {
				t.Fatalf("expected hole namer deleted: has=%v err=%v", has, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = st.ViewBlocks(ctx, func(_ *Records, blocks block.StoreOps) error {
		for _, ref := range []*block.BlockRef{listless, heldListless, parent, heldParent} {
			if exists, err := blocks.GetBlockExists(ctx, ref); err != nil || exists {
				t.Fatalf("expected block %s swept: exists=%v err=%v", ref.MarshalString(), exists, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestUnrefListlessBirthBeforeFlipSurvivesSweep verifies that if an
// unreferenced listless stored block is popped into kindUnmarked while Open and
// then born from content via Land before the flip, Land clears kindUnmarked so
// the subsequent flip + sweep does not delete the newly-live block.
func TestUnrefListlessBirthBeforeFlipSurvivesSweep(t *testing.T) {
	ctx := t.Context()
	st := newHeldTestStore()

	data := []byte("listless-reborn-before-flip")
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := BlockKey(ref)

	// Seed an adopted format 13 Open Volume with a listless stored block on the front.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		if _, err := blocks.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data}}); err != nil {
			return err
		}
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindUnmarked, runComplete), listMark); err != nil {
			return err
		}
		return rec.addFront(ctx, key)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate unrefPopSlice having moved ref into kindUnmarked while Open
	// (before flip), then Land stores ref from content under a live root.
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		if err := rec.tx.Set(ctx, rec.key(kindUnmarked, key), nil); err != nil {
			return err
		}
		if err := rec.tx.Delete(ctx, rec.key(kindFront, key)); err != nil {
			return err
		}
		_, err := Land(ctx, rec, blocks, time.Now(),
			[]*block.PutBatchEntry{{Ref: ref, Data: data, RefsKnown: true}},
			PutHold{Mode: HeldOff},
			BucketRoots{BucketID: "b", Roots: []block.NamedRoot{{Name: "live", Ref: ref}}},
		)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Flip, sweep, and settle: the newly-born live block MUST survive.
	col := NewCollector(st, CollectorOptions{Frees: true, Grace: time.Millisecond})
	var settled bool
	for range 20 {
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if res.Settled {
			settled = true
		}
		if !res.More {
			break
		}
	}
	if !settled {
		t.Fatalf("expected generation to flip, sweep, and settle")
	}
	err = st.ViewBlocks(ctx, func(rec *Records, blocks block.StoreOps) error {
		exists, err := blocks.GetBlockExists(ctx, ref)
		if err != nil || !exists {
			t.Fatalf("live block deleted by sweep: exists=%v err=%v", exists, err)
		}
		listed, err := rec.listed(ctx, key)
		if err != nil || !listed {
			t.Fatalf("live block child list deleted by sweep: listed=%v err=%v", listed, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var _ Store = (*heldTestStore)(nil)
var _ kvtx.Store = (*store_inmem.Store)(nil)
