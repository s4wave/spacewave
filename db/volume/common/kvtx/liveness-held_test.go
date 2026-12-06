package kvtx

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestFormat13LiveWiringAndCopyReachable verifies end-to-end format 13 live
// wiring on a Volume: OpenEpoch advancement, background owe pass completion,
// held-only cross-bucket refs landing as Foreign, undeclared absent walk refs
// returning MissingChildrenError, and CopyReachable downgrading to format 12.
func TestFormat13LiveWiringAndCopyReachable(t *testing.T) {
	// Create a format 12 Volume, close it, and stamp format 13 on the store.
	ctx := t.Context()
	kv := store_inmem.NewStore()
	keys := store_kvkey.NewDefaultKVKey()
	vol12, err := NewVolume(ctx, "f13-test", keys, kv, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := vol12.Close(); err != nil {
		t.Fatal(err)
	}
	tx, err := kv.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, keys.GetFormatVersionKey(), store_kvkey.MarshalFormatVersion(store_kvkey.FormatHeld)); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Open the stamped store at format 13 and wait for background upkeep.
	vol, err := NewVolume(ctx, "f13-test", keys, kv, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatalf("open format 13 volume: %v", err)
	}
	defer func() { _ = vol.Close() }()
	if !vol.heldFormat() {
		t.Fatalf("expected heldFormat=true on format 13 volume")
	}
	if vol.heldDone != nil {
		<-vol.heldDone
	}

	// Verify OpenEpoch was advanced and HeldUpgrade.Done is set.
	state, _, err := vol.ReadLiveness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.GetOpenEpoch() == 0 || !state.GetHeldUpgrade().GetDone() {
		t.Fatalf("expected OpenEpoch>0 and HeldUpgrade.Done=true, got epoch=%d done=%v",
			state.GetOpenEpoch(), state.GetHeldUpgrade().GetDone())
	}

	// Putting a block with an undeclared absent walk child must fail Missing.
	absentWalk, err := block.BuildBlockRef([]byte("f13-absent-walk"), nil)
	if err != nil {
		t.Fatal(err)
	}
	badData := []byte("f13-parent-missing")
	badRef, err := block.BuildBlockRef(badData, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = vol.PutBlockBatch(ctx, []*block.PutBatchEntry{{
		Ref:       badRef,
		Data:      badData,
		Refs:      []*block.BlockRef{absentWalk},
		RefsKnown: true,
	}})
	var missingErr *block_gc.MissingChildrenError
	if !errors.As(err, &missingErr) {
		t.Fatalf("expected MissingChildrenError for undeclared absent walk child, got %v", err)
	}

	// Putting a block with a held-only cross-bucket ref succeeds and keeps kindHeld.
	foreignRoot, err := block.BuildBlockRef([]byte("f13-foreign-root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	okData := []byte("f13-parent-foreign")
	okRef, err := block.BuildBlockRef(okData, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vol.PutBlockBatch(ctx, []*block.PutBatchEntry{{
		Ref:       okRef,
		Data:      okData,
		HeldRefs:  []*block.BlockRef{foreignRoot},
		RefsKnown: true,
	}}); err != nil {
		t.Fatalf("PutBlockBatch with HeldRefs: %v", err)
	}
	// Putting a block through PutBlock with HeldRefs preserves kindHeld.
	singleData := []byte("f13-single-put-foreign")
	singleRef, _, err := vol.PutBlock(ctx, singleData, &block.PutOpts{
		HeldRefs:  []*block.BlockRef{foreignRoot},
		RefsKnown: true,
	})
	if err != nil {
		t.Fatalf("PutBlock with HeldRefs: %v", err)
	}
	if err := vol.SetRoots(ctx, nil, []block.NamedRoot{
		{Name: "head", Ref: okRef},
		{Name: "single", Ref: singleRef},
	}); err != nil {
		t.Fatalf("SetRoots: %v", err)
	}
	if err := (collectorStore{v: vol}).View(ctx, func(rec *block_gc.Records) error {
		ch, ok, err := rec.GetEdges(ctx, singleRef)
		if err != nil || !ok {
			t.Fatalf("GetEdges(%s) ok=%v err=%v", singleRef.MarshalString(), ok, err)
		}
		if len(ch.Held) != 1 || !block_gc.SameRef(ch.Held[0], foreignRoot) {
			t.Fatalf("GetEdges(%s).Held = %v, want [%s]", singleRef.MarshalString(), ch.Held, foreignRoot.MarshalString())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// CopyStore preserves format 13, while CopyReachable downgrades to format 12.
	if err := vol.Close(); err != nil {
		t.Fatal(err)
	}
	rawDst := store_inmem.NewStore()
	if err := CopyStore(ctx, kv, rawDst, keys, nil); err != nil {
		t.Fatalf("CopyStore from format 13: %v", err)
	}
	rawVer, err := readFormatVersion(ctx, rawDst, keys)
	if err != nil || rawVer != store_kvkey.FormatHeld {
		t.Fatalf("CopyStore destination format = %d (err=%v), want %d", rawVer, err, store_kvkey.FormatHeld)
	}
	dst := store_inmem.NewStore()
	if err := CopyReachable(ctx, kv, dst, keys, CopyReachableOptions{}, nil); err != nil {
		t.Fatalf("CopyReachable from format 13: %v", err)
	}
	dstVer, err := readFormatVersion(ctx, dst, keys)
	if err != nil || dstVer != store_kvkey.FormatVersion {
		t.Fatalf("copied destination format = %d (err=%v), want %d", dstVer, err, store_kvkey.FormatVersion)
	}
}
