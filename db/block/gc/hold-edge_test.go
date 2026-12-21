package block_gc

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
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

// TestPushOwedBatchAndUnrunParked verifies batched unrunParked and
// pushOwedBatch across a mixed page: deleted-since-snapshot parked key, marked
// and unmarked kindReleased blocks sharing duplicate children, > pushOwedChunk
// unique children, marked/unmarked/unlisted/written-off-hole/Foreign targets,
// and pushedUnborn detection.
func TestPushOwedBatchAndUnrunParked(t *testing.T) {
	ctx := t.Context()
	st := newHeldTestStore()

	mkRef := func(label string) (*block.BlockRef, []byte) {
		r, err := block.BuildBlockRef([]byte(label), nil)
		if err != nil {
			t.Fatal(err)
		}
		return r, BlockKey(r)
	}

	// Build parents and diverse child states plus > pushOwedChunk extra marked
	// children to exercise chunking.
	_, pMarkedKey := mkRef("parent-marked")
	_, pUnmarkedKey := mkRef("parent-unmarked")
	_, pGoneKey := mkRef("parent-gone")

	_, cMarkedKey := mkRef("child-marked")
	_, cUnmarkedKey := mkRef("child-unmarked")
	_, cUnlistedOneKey := mkRef("child-unlisted-one")
	cUnlistedTwoRef, cUnlistedTwoKey := mkRef("child-unlisted-two")
	_, cWrittenOffKey := mkRef("child-written-off")
	_, cForeignKey := mkRef("child-foreign")

	extraRefs := make([]*block.BlockRef, pushOwedChunk+12)
	extraKeys := make([][]byte, len(extraRefs))
	for i := range extraRefs {
		extraRefs[i], extraKeys[i] = mkRef(fmt.Sprintf("extra-marked-%03d", i))
	}

	allChildrenA := append([][]byte{cMarkedKey, cUnmarkedKey, cUnlistedOneKey, cWrittenOffKey, cForeignKey}, extraKeys...)
	allChildrenB := [][]byte{cMarkedKey, cUnmarkedKey, cUnlistedTwoKey, cWrittenOffKey}

	encodeRawList := func(marked bool, keys [][]byte) []byte {
		sorted := slices.Clone(keys)
		slices.SortFunc(sorted, bytes.Compare)
		sorted = slices.CompactFunc(sorted, bytes.Equal)
		var out []byte
		if marked {
			out = append(out, listMark...)
		}
		for _, k := range sorted {
			out = append(out, k...)
		}
		return out
	}

	// Seed records and snapshot a page containing pMarked, pUnmarked, and pGone.
	var page keyPage
	err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state := &LivenessState{
			Adoption:    Adoption_ADOPTION_UNADOPTED,
			Generation:  Generation_GENERATION_OPEN,
			HeldUpgrade: &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		// Mark parents as released and in kindUnmarked.
		for idx, pk := range [][]byte{pMarkedKey, pUnmarkedKey, pGoneKey} {
			rk := binary.BigEndian.AppendUint64(nil, uint64(idx+1))
			rk = append(rk, pk...)
			if err := rec.tx.Set(ctx, rec.key(kindReleased, rk), nil); err != nil {
				return err
			}
			if err := rec.tx.Set(ctx, rec.key(kindUnmarked, pk), nil); err != nil {
				return err
			}
		}
		if err := rec.tx.Set(ctx, rec.key(kindChildren, pMarkedKey), encodeRawList(true, allChildrenA)); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindChildren, pUnmarkedKey), encodeRawList(false, allChildrenB)); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindChildren, cMarkedKey), listMark); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindChildren, cUnmarkedKey), nil); err != nil {
			return err
		}
		for _, ek := range extraKeys {
			if err := rec.tx.Set(ctx, rec.key(kindChildren, ek), listMark); err != nil {
				return err
			}
		}
		// cUnlistedOneKey has no count record (implied 1 -> pushedUnborn=true);
		// cUnlistedTwoKey has holders=2; cWrittenOffKey is written off;
		// cForeignKey has a Foreign record cleared by addFront.
		if err := rec.SetHolders(ctx, cUnlistedTwoRef, 2, 0); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindHole, cWrittenOffKey), holeWrittenOff); err != nil {
			return err
		}
		return rec.tx.Set(ctx, rec.key(kindForeign, cForeignKey), nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = st.View(ctx, func(rec *Records) error {
		return rec.readKeys(ctx, &page, kindReleased, nil, sliceRecords, nil)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Delete pGone's released entry before running unrunParked to exercise the
	// deleted-since-snapshot filter.
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		rk := binary.BigEndian.AppendUint64(nil, 3)
		rk = append(rk, pGoneKey...)
		return rec.tx.Delete(ctx, rec.key(kindReleased, rk))
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run unrunParked and verify pushedUnborn and exact record transitions.
	var pushedUnborn bool
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		if err := rec.unrunParked(ctx, kindReleased, &page); err != nil {
			return err
		}
		pushedUnborn = rec.PushedUnborn()
		return nil
	})
	if err != nil {
		t.Fatalf("unrunParked: %v", err)
	}
	if !pushedUnborn {
		t.Fatalf("PushedUnborn = false, want true for unlisted implied-1 child")
	}

	err = st.View(ctx, func(rec *Records) error {
		// Marked parent left kindUnmarked; unmarked parent and deleted-since-snapshot stayed.
		if has, _ := rec.tx.Exists(ctx, rec.key(kindUnmarked, pMarkedKey)); has {
			t.Fatalf("expected marked parent removed from kindUnmarked")
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindUnmarked, pUnmarkedKey)); !has {
			t.Fatalf("expected unmarked parent to remain in kindUnmarked")
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindUnmarked, pGoneKey)); !has {
			t.Fatalf("expected gone parked key skipped without touching kindUnmarked")
		}
		// Front membership: cUnmarked, cUnlistedOne, cUnlistedTwo, cForeign on front;
		// cMarked, cWrittenOff, and all extra marked children NOT on front.
		for _, wantOn := range [][]byte{cUnmarkedKey, cUnlistedOneKey, cUnlistedTwoKey, cForeignKey} {
			if has, _ := rec.tx.Exists(ctx, rec.key(kindFront, wantOn)); !has {
				t.Fatalf("expected child %x on kindFront", wantOn)
			}
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindForeign, cForeignKey)); has {
			t.Fatalf("expected kindForeign cleared when pushed onto kindFront")
		}
		for _, wantOff := range append([][]byte{cMarkedKey, cWrittenOffKey}, extraKeys...) {
			if has, _ := rec.tx.Exists(ctx, rec.key(kindFront, wantOff)); has {
				t.Fatalf("unexpected child %x on kindFront", wantOff)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// testAdoptWatcherStore wraps heldTestStore with AdoptWatcher + UpkeepSlices so
// tests can observe Clearing progress and run timed slices.
type testAdoptWatcherStore struct {
	*heldTestStore
	budget   time.Duration
	progress []AdoptProgress
}

func (s *testAdoptWatcherStore) UpkeepSliceBudget() time.Duration { return s.budget }
func (s *testAdoptWatcherStore) AdoptProgress(p AdoptProgress) {
	s.progress = append(s.progress, p)
}

// TestCountChildrenTimedResumesPastMidListBorn verifies that a block born
// between cur.After and a mid-list cur.List does not wipe cur.List/cur.Child
// and cause double counting, and verifies batched small-list counting and
// Clearing AdoptProgress emission.
func TestCountChildrenTimedResumesPastMidListBorn(t *testing.T) {
	ctx := t.Context()
	st := &testAdoptWatcherStore{heldTestStore: newHeldTestStore(), budget: time.Hour}

	mkRef := func(label string) (*block.BlockRef, []byte) {
		r, err := block.BuildBlockRef([]byte(label), nil)
		if err != nil {
			t.Fatal(err)
		}
		return r, BlockKey(r)
	}

	// Create 3 sorted parent keys A < B < C and > holdChunk children for C plus
	// > holdBatch small parents to exercise both mid-list resume and cross-list
	// holdBatch flushing.
	type keyedRef struct {
		ref *block.BlockRef
		key []byte
	}
	const smallParents = 64
	var parents []keyedRef
	for i := range smallParents + 3 {
		r, k := mkRef(fmt.Sprintf("p-%04d", i))
		parents = append(parents, keyedRef{ref: r, key: k})
	}
	slices.SortFunc(parents, func(a, b keyedRef) int { return bytes.Compare(a.key, b.key) })
	parentA, parentB, parentC := parents[0], parents[1], parents[2]

	cKids := make([]*block.BlockRef, holdChunk+10)
	for i := range cKids {
		cKids[i], _ = mkRef(fmt.Sprintf("ckid-%03d", i))
	}
	slices.SortFunc(cKids, func(a, b *block.BlockRef) int { return bytes.Compare(BlockKey(a), BlockKey(b)) })
	midChild := BlockKey(cKids[holdChunk-1])

	kidsPerParent := holdBatch/smallParents + 1
	smallKids := make([]*block.BlockRef, smallParents*kidsPerParent)
	for i := range smallKids {
		smallKids[i], _ = mkRef(fmt.Sprintf("small-kid-%04d", i))
	}

	// Seed an adopting Volume positioned mid-list on parentC after midChild,
	// with parentB born between parentA and parentC (marked in kindAdoptBorn),
	// plus holdBatch+17 small lists after parentC with distinct children so
	// len(h) crosses holdBatch.
	const runID = "run-midlist-born"
	err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state := &LivenessState{
			Adoption:    Adoption_ADOPTION_ADOPTING,
			AdoptionRun: runID,
			AdoptCursor: &AdoptCursor{
				Run:   runID,
				Phase: AdoptPhase_ADOPT_PHASE_CHILDREN,
				After: parentA.key,
				List:  parentC.key,
				Child: midChild,
			},
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		// Born parentB sits strictly between cur.After (parentA) and cur.List (parentC).
		if err := rec.tx.Set(ctx, rec.key(kindChildren, parentB.key), EncodeChildren(cKids)); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindAdoptBorn, parentB.key), nil); err != nil {
			return err
		}
		// parentC holds all cKids; pre-seed counts for the already-counted prefix [0..holdChunk-1].
		if err := rec.tx.Set(ctx, rec.key(kindChildren, parentC.key), EncodeChildren(cKids)); err != nil {
			return err
		}
		for i := range holdChunk {
			if err := rec.tx.Set(ctx, rec.key(kindCount, BlockKey(cKids[i])), binary.AppendUvarint(nil, 1)); err != nil {
				return err
			}
		}

		// Remaining small parents hold distinct children so len(h) crosses
		// holdBatch within a single sliceRecords scan.
		for idx, p := range parents[3:] {
			list := EncodeChildren(smallKids[idx*kidsPerParent : (idx+1)*kidsPerParent])
			if err := rec.tx.Set(ctx, rec.key(kindChildren, p.key), list); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run countChildrenTimed; every cKid must have count == 1 (none double-counted!)
	// and smallKid must have count == len(parents)-3.
	a := &adoption{store: st, run: runID, res: &AdoptResult{}, budget: time.Hour}
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		cur := state.GetAdoptCursor()
		_, _, err = a.countChildrenTimed(ctx, rec, blocks, state, cur, startClock(time.Hour))
		return err
	})
	if err != nil {
		t.Fatalf("countChildrenTimed: %v", err)
	}
	err = st.View(ctx, func(rec *Records) error {
		for i, kid := range cKids {
			val, found, err := rec.tx.Get(ctx, rec.key(kindCount, BlockKey(kid)))
			if err != nil || !found {
				t.Fatalf("cKids[%d] missing count: found=%v err=%v", i, found, err)
			}
			n, err := parseCount(val)
			if err != nil || n != 1 {
				t.Fatalf("cKids[%d] count = %d (err=%v), want 1 (must not double-count across born B)", i, n, err)
			}
		}
		for i, kid := range smallKids {
			val, found, err := rec.tx.Get(ctx, rec.key(kindCount, BlockKey(kid)))
			if err != nil || !found {
				t.Fatalf("smallKids[%d] missing count: found=%v err=%v", i, found, err)
			}
			n, err := parseCount(val)
			if err != nil || n != 1 {
				t.Fatalf("smallKids[%d] count = %d (err=%v), want 1", i, n, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Also verify clearRun emits Clearing AdoptProgress only for non-empty pages.
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		return rec.SetState(ctx, &LivenessState{
			Adoption:                   Adoption_ADOPTION_UNADOPTED,
			AdoptionRun:                "clear-run",
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := clearRun(ctx, st, "clear-run"); err != nil {
		t.Fatalf("clearRun: %v", err)
	}

	// Only kindCount and kindAdoptBorn were non-empty, so clearing slices
	// should cover only those two kinds (the other 9 empty kinds stay silent).
	wantClear := (len(cKids)+len(smallKids)+clearSliceRecords-1)/clearSliceRecords + 1
	if len(st.progress) != wantClear {
		t.Fatalf("clearRun progress = %d slices (%+v), want %d", len(st.progress), st.progress, wantClear)
	}
	for i, p := range st.progress {
		if !p.Clearing || p.Slices != uint64(i+1) {
			t.Fatalf("clearRun progress[%d] = %+v, want Clearing slice %d", i, p, i+1)
		}
	}
}

// orphanTestStore adds BlockPageScanner to heldTestStore so tests can exercise
// Collector.sweepOrphans and observe scan calls.
type orphanTestStore struct {
	*heldTestStore
	scanCalls   int
	unsupported bool
	format12    bool
}

func (s *orphanTestStore) Update(ctx context.Context, fn func(*Records, block.StoreOps) error) error {
	return s.heldTestStore.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		if s.format12 {
			rec.SetHeldFormat(false)
		}
		return fn(rec, blocks)
	})
}

func (s *orphanTestStore) View(ctx context.Context, fn func(*Records) error) error {
	return s.heldTestStore.View(ctx, func(rec *Records) error {
		if s.format12 {
			rec.SetHeldFormat(false)
		}
		return fn(rec)
	})
}

func (s *orphanTestStore) ScanUnlistedBlockPage(ctx context.Context, after []byte, stepLimit, candidateLimit int) (BlockPage, error) {
	s.scanCalls++
	if s.unsupported || stepLimit <= 0 || candidateLimit <= 0 {
		return BlockPage{Last: after, Unsupported: true}, nil
	}
	tx, err := s.kv.NewTransaction(ctx, false)
	if err != nil {
		return BlockPage{Last: after}, err
	}
	defer tx.Discard()
	prefix := store_kvkey.NewDefaultKVKey().GetBlockFullPrefix()
	it := tx.Iterate(ctx, prefix, true, false)
	defer it.Close()
	kvtx.ShowDeleted(it)
	if after == nil {
		it.Next()
	} else if err := it.Seek(append(bytes.Clone(after), 0)); err != nil {
		return BlockPage{Last: after}, err
	}
	rec := NewRecords(tx, s.prefix)
	page := BlockPage{Last: after}
	for steps := 0; it.Valid(); {
		if steps >= stepLimit {
			page.Full = true
			break
		}
		steps++
		key := bytes.Clone(it.Key())
		del := kvtx.Deleted(it)
		it.Next()
		page.Last = key
		if del {
			continue
		}
		ref := &block.BlockRef{}
		if ref.UnmarshalVT(key[len(prefix):]) != nil || ref.GetHash().Validate() != nil {
			page.Skipped = true
			continue
		}
		listed, err := rec.listed(ctx, BlockKey(ref))
		if err != nil {
			return BlockPage{Last: after}, err
		}
		if !listed {
			page.Refs = append(page.Refs, ref)
			if len(page.Refs) >= candidateLimit {
				page.Full = it.Valid()
				break
			}
		}
	}
	return page, it.Err()
}

// TestSettledOrphanSweep verifies Collector.sweepOrphans against OrphanSweep.tla:
// unreferenced listless blocks (and ripe zero/revoke records) under h/ are
// deleted after Settled + Grace; listed, counted, classified (hole/pending/peer),
// and unnetted-up blocks survive without livelocking unrelated orphan deletion;
// kindOrphansClear is stamped only once no unlisted or unparseable block was
// skipped and addRev matches; reopen and SetFrees clear kindOrphansClear; and
// BlockDomain (Unsupported) never stamps kindOrphansClear.
func TestSettledOrphanSweep(t *testing.T) {
	ctx := t.Context()
	st := &orphanTestStore{heldTestStore: newHeldTestStore()}

	mkBlock := func(label string) (*block.BlockRef, []byte, []byte) {
		data := []byte("orphan-sweep-" + label)
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref, BlockKey(ref), data
	}

	orphanRef, orphanKey, orphanData := mkBlock("unreferenced")
	revokeRef, revokeKey, revokeData := mkBlock("ripe-revoke")
	countedRef, countedKey, countedData := mkBlock("in-grace-counted")
	liveRef, liveKey, liveData := mkBlock("listed-live")
	peerRef, peerKey, peerData := mkBlock("classified-peer")
	holeRef, holeKey, holeData := mkBlock("classified-hole")
	pendingRef, pendingKey, pendingData := mkBlock("classified-pending")

	// Seed an adopted, GENERATION_SETTLED, past-Grace Volume with all blocks
	// stored under h/, a stale kindForeign on orphanRef, and a ripe revokeRecord
	// on revokeRef.
	err := st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		if _, err := blocks.PutBlockBatch(ctx, []*block.PutBatchEntry{
			{Ref: orphanRef, Data: orphanData},
			{Ref: revokeRef, Data: revokeData},
			{Ref: countedRef, Data: countedData},
			{Ref: liveRef, Data: liveData},
			{Ref: peerRef, Data: peerData},
			{Ref: holeRef, Data: holeData},
			{Ref: pendingRef, Data: pendingData},
		}); err != nil {
			return err
		}
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptionRun:                "run-1",
			AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
			UpSeq:                      10,
			UpCursor:                   10,
			Generation:                 Generation_GENERATION_SETTLED,
			GenerationVerifierRevision: ListVerifierRevision,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_SETTLED},
		}
		if err := rec.CertifyGeneration(ctx); err != nil {
			return err
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindChildren, liveKey), listMark); err != nil {
			return err
		}
		if err := rec.SetHolders(ctx, countedRef, 2, 0); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindCount, revokeKey), revokeRecord(5)); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindPeer, peerKey), nil); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindHole, holeKey), nil); err != nil {
			return err
		}
		if err := rec.tx.Set(ctx, rec.key(kindPending, pendingKey), []byte{0, 0, 0, 0, 0, 0, 0, 1}); err != nil {
			return err
		}
		return rec.tx.Set(ctx, rec.key(kindForeign, orphanKey), nil)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Pass 1: deletes orphanRef (+ kindForeign) and revokeRef (+ ripe revoke
	// count), preserves live/counted/peer/hole/pending, and does NOT stamp
	// kindOrphansClear.
	col := NewCollector(st, CollectorOptions{Frees: true, Grace: time.Millisecond})
	res, err := col.Collect(ctx)
	if err != nil {
		t.Fatalf("pass 1 Collect: %v", err)
	}
	if res.Swept != 2 {
		t.Fatalf("pass 1 Swept = %d, want 2", res.Swept)
	}
	err = st.ViewBlocks(ctx, func(rec *Records, blocks block.StoreOps) error {
		for _, gone := range []*block.BlockRef{orphanRef, revokeRef} {
			if exists, _ := blocks.GetBlockExists(ctx, gone); exists {
				t.Fatalf("expected orphan %s deleted", gone.MarshalString())
			}
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindForeign, orphanKey)); has {
			t.Fatalf("expected stale kindForeign deleted with orphan")
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindCount, revokeKey)); has {
			t.Fatalf("expected ripe revokeRecord deleted with orphan")
		}
		for _, keep := range []*block.BlockRef{liveRef, countedRef, peerRef, holeRef, pendingRef} {
			if exists, _ := blocks.GetBlockExists(ctx, keep); !exists {
				t.Fatalf("expected block %s preserved", keep.MarshalString())
			}
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindOrphansClear)); has {
			t.Fatalf("kindOrphansClear must not be stamped while unlisted blocks were skipped")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Non-livelock test: write an unnetted up log entry naming upRef while
	// another unrelated orphan (otherOrphan) is also present. orphanSweepSlice
	// must inspect the unnetted up page inline, keep upRef, AND still delete
	// otherOrphan in the same slice without livelocking!
	upRef, upKey, upData := mkBlock("unnetted-up")
	otherRef, _, otherData := mkBlock("unrelated-orphan-under-fg-writes")
	err = st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		if _, err := blocks.PutBlockBatch(ctx, []*block.PutBatchEntry{
			{Ref: upRef, Data: upData},
			{Ref: otherRef, Data: otherData},
		}); err != nil {
			return err
		}
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		if _, err := rec.logUps(ctx, state, [][]byte{upKey}, false); err != nil {
			return err
		}
		return rec.SetState(ctx, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed col's adoption identity so orphanSweepSlice runs against the current adoption.
	err = st.View(ctx, func(rec *Records) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		col.orphanAdoptAt = state.GetAdoptAtUnixMilli()
		col.orphanAdoptRun = state.GetAdoptionRun()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var sliceRes CollectResult
	more, done, err := col.orphanSweepSlice(ctx, []*block.BlockRef{upRef, otherRef}, nil, false, &sliceRes)
	if err != nil || more || !done || sliceRes.Swept != 1 {
		t.Fatalf("orphanSweepSlice under unnetted up log = (more=%v done=%v swept=%d err=%v), want (false, true, 1, nil)", more, done, sliceRes.Swept, err)
	}
	err = st.ViewBlocks(ctx, func(_ *Records, blocks block.StoreOps) error {
		if exists, _ := blocks.GetBlockExists(ctx, upRef); !exists {
			t.Fatalf("orphan behind unnetted up log must survive")
		}
		if exists, _ := blocks.GetBlockExists(ctx, otherRef); exists {
			t.Fatalf("unrelated orphan must still be deleted without livelocking under foreground writes")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Net the up log (giving upRef kindCount=2), then clear all remaining
	// counts/classifications so the next Collect sweeps all 5 orphans and stamps
	// kindOrphansClear.
	if _, err := col.Collect(ctx); err != nil {
		t.Fatalf("pass 2 Collect: %v", err)
	}
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		for _, k := range [][]byte{
			rec.key(kindCount, countedKey),
			rec.key(kindCount, upKey),
			rec.key(kindPeer, peerKey),
			rec.key(kindHole, holeKey),
			rec.key(kindPending, pendingKey),
		} {
			if err := rec.tx.Delete(ctx, k); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err = col.Collect(ctx)
	if err != nil {
		t.Fatalf("pass 3 Collect: %v", err)
	}
	if res.Swept != 5 {
		t.Fatalf("pass 3 Swept = %d, want 5", res.Swept)
	}
	err = st.ViewBlocks(ctx, func(rec *Records, blocks block.StoreOps) error {
		if exists, _ := blocks.GetBlockExists(ctx, liveRef); !exists {
			t.Fatalf("live block must survive orphan sweep")
		}
		for _, gone := range []*block.BlockRef{countedRef, peerRef, holeRef, pendingRef, upRef} {
			if exists, _ := blocks.GetBlockExists(ctx, gone); exists {
				t.Fatalf("expected orphan %s swept", gone.MarshalString())
			}
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindOrphansClear)); !has {
			t.Fatalf("expected kindOrphansClear stamped once no unlisted block was skipped")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Pass 4 with a fresh Collector (simulating daemon restart): kindOrphansClear
	// short-circuits in one point read without calling ScanUnlistedBlockPage.
	st.scanCalls = 0
	colRestart := NewCollector(st, CollectorOptions{Frees: true, Grace: time.Millisecond})
	if _, err := colRestart.Collect(ctx); err != nil {
		t.Fatalf("restart Collect: %v", err)
	}
	if st.scanCalls != 0 {
		t.Fatalf("restart Collect called ScanUnlistedBlockPage %d times, want 0 with kindOrphansClear", st.scanCalls)
	}

	// Verify reopen clears kindOrphansClear and raises addRev.
	var revBefore uint64
	err = st.View(ctx, func(rec *Records) error {
		var err error
		revBefore, err = rec.addRev(ctx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		return rec.reopen(ctx, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = st.View(ctx, func(rec *Records) error {
		if has, _ := rec.tx.Exists(ctx, rec.key(kindOrphansClear)); has {
			t.Fatalf("reopen must delete kindOrphansClear")
		}
		revAfter, err := rec.addRev(ctx)
		if err != nil || revAfter <= revBefore {
			t.Fatalf("reopen addRev = %d (before %d, err=%v), want raised", revAfter, revBefore, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify SetFrees(true) deletes kindOrphansClear on a Settled Volume.
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		state.Generation = Generation_GENERATION_SETTLED
		state.Frees = false
		if err := rec.CertifyGeneration(ctx); err != nil {
			return err
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		return rec.MarkOrphansClear(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetFrees(ctx, st, true); err != nil {
		t.Fatalf("SetFrees(true): %v", err)
	}
	err = st.View(ctx, func(rec *Records) error {
		if has, _ := rec.tx.Exists(ctx, rec.key(kindOrphansClear)); has {
			t.Fatalf("SetFrees(true) must delete kindOrphansClear")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify Unsupported (BlockDomain) never stamps kindOrphansClear.
	bdStore := &orphanTestStore{heldTestStore: newHeldTestStore(), unsupported: true}
	err = bdStore.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		if err := rec.CertifyGeneration(ctx); err != nil {
			return err
		}
		return rec.SetState(ctx, &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
			Generation:                 Generation_GENERATION_SETTLED,
			GenerationVerifierRevision: ListVerifierRevision,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	bdCol := NewCollector(bdStore, CollectorOptions{Frees: true, Grace: time.Millisecond})
	if _, err := bdCol.Collect(ctx); err != nil {
		t.Fatalf("BlockDomain Collect: %v", err)
	}
	err = bdStore.View(ctx, func(rec *Records) error {
		if has, _ := rec.tx.Exists(ctx, rec.key(kindOrphansClear)); has {
			t.Fatalf("Unsupported (BlockDomain) store must never stamp kindOrphansClear")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestScanHolesForgetsOffFrontRecoveredHole verifies that an off-front
// holeRecovered entry (created by RecoverPending, which deletes kindFront)
// whose only namer is later parked and released does not deadlock the flip:
// WriteOffHoles still refuses ErrHoleOwed while the released parent exists,
// and Collector.scanHoles pushes the hole onto kindFront so unrefScan proves
// zero live holders, forgets kindHole and kindHoleNamer, and lets the volume
// flip and settle.
func TestScanHolesForgetsOffFrontRecoveredHole(t *testing.T) {
	ctx := t.Context()
	st := newHeldTestStore()
	now := time.Now()

	// Seed an adopted Open format-13 store with HeldUpgrade.Done and Frees=true.
	if err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		return rec.SetState(ctx, &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptAtUnixMilli:           now.Add(-time.Hour).UnixMilli(),
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			Frees:                      true,
			OpenEpoch:                  1,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		})
	}); err != nil {
		t.Fatal(err)
	}

	parentData := []byte("scan-holes-parent")
	parent, err := block.BuildBlockRef(parentData, nil)
	if err != nil {
		t.Fatal(err)
	}
	pending := testRef(t, "scan-holes-pending")

	// Land parent with pending child (AbsentPending) and root it.
	if err := st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		_, err := Land(ctx, rec, blocks, now.Add(-time.Hour),
			[]*block.PutBatchEntry{{
				Ref:       parent,
				Data:      parentData,
				Refs:      []*block.BlockRef{pending},
				RefsKnown: true,
			}},
			PutHold{DefaultAbsent: AbsentPending},
			BucketRoots{BucketID: "b", Roots: []block.NamedRoot{{Name: "r", Ref: parent}}},
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate restart (OpenEpoch=2) and run RecoverPending: pending becomes
	// off-front holeRecovered with parent in kindHoleNamer.
	if err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		s, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		s.OpenEpoch = 2
		return rec.SetState(ctx, s)
	}); err != nil {
		t.Fatal(err)
	}
	recRes, err := RecoverPending(ctx, st)
	if err != nil || recRes.Recovered != 1 {
		t.Fatalf("RecoverPending: res=%+v err=%v", recRes, err)
	}

	// Verify pending is off-front holeRecovered.
	pkey := BlockKey(pending)
	if err := st.View(ctx, func(rec *Records) error {
		if fronted, _ := rec.tx.Exists(ctx, rec.key(kindFront, pkey)); fronted {
			t.Fatalf("expected RecoverPending to clear kindFront")
		}
		val, ok, _ := rec.tx.Get(ctx, rec.key(kindHole, pkey))
		if !ok || !bytes.Equal(val, holeRecovered) {
			t.Fatalf("expected holeRecovered, got ok=%v val=%q", ok, val)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Run collector while root is still live: hole must stay and flip must not run.
	col := NewCollector(st, CollectorOptions{
		Frees: true,
		Grace: time.Millisecond,
		Now:   func() time.Time { return now },
	})
	for range 4 {
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatalf("Collect while live: %v", err)
		}
		if res.Flipped {
			t.Fatalf("unexpected flip while live parent names recovered hole")
		}
	}

	// Delete the root so parent is parked & released, dropping pending to 1 holder.
	if err := st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		_, err := Land(ctx, rec, blocks, now.Add(-time.Hour), nil, PutHold{},
			BucketRoots{BucketID: "b", Roots: []block.NamedRoot{{Name: "r", Previous: parent}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Run collector passes until settled.
	var settled bool
	for range 12 {
		now = now.Add(time.Second)
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatalf("Collect after root delete: %v", err)
		}
		if res.Settled {
			settled = true
			break
		}
	}
	if !settled {
		t.Fatalf("expected collector to forget off-front holeRecovered and settle")
	}

	// Confirm kindHole, kindHoleNamer, and kindFront are gone and kindHolesClear is set.
	if err := st.View(ctx, func(rec *Records) error {
		if has, _ := rec.tx.Exists(ctx, rec.key(kindHole, pkey)); has {
			t.Fatalf("expected kindHole deleted after forgetting unreferenced holeRecovered")
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindFront, pkey)); has {
			t.Fatalf("expected kindFront deleted")
		}
		if has, _ := rec.anyKey(ctx, rec.key(kindHoleNamer, pkey)); has {
			t.Fatalf("expected kindHoleNamer entries deleted")
		}
		if has, _ := rec.tx.Exists(ctx, rec.key(kindHolesClear)); !has {
			t.Fatalf("expected kindHolesClear set once no holes remain")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

var _ Store = (*heldTestStore)(nil)
var _ kvtx.Store = (*store_inmem.Store)(nil)
