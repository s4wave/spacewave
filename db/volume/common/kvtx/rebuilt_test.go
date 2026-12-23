package kvtx

import (
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	"github.com/s4wave/spacewave/db/volume"
)

// TestStampRebuiltStore checks that a store of child lists written outside a
// Volume opens once stamped without an upgrade, and that its roots alone keep
// what they reach through an adoption and a collection.
func TestStampRebuiltStore(t *testing.T) {
	// List an old head, a new head that shares a block with it, and a block
	// neither reaches.
	ctx := t.Context()
	store := newGuardedStore(t)
	tr := testTree{}
	shared := tr.add(t, "shared")
	tr.add(t, "old leaf")
	oldHead := tr.add(t, "old head", "shared", "old leaf")
	newHead := tr.add(t, "new head", "shared")
	garbage := tr.add(t, "garbage")
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for _, entry := range tr {
		if err := OpenRecords(tx).PutChildren(ctx, entry.Ref, entry.Refs); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Unstamped, the store looks like one of the first format.
	conf := &store_kvtx.Config{RefuseFormatUpgrade: true, CollectorFrees: true}
	if _, err := NewVolume(ctx, "test/liveness", store_kvkey.NewDefaultKVKey(), store, conf, false, false, nil, nil); !errors.Is(err, volume.ErrFormatUpgradeRefused) {
		t.Fatalf("open unstamped: %v, want ErrFormatUpgradeRefused", err)
	}

	// A root the store does not list is refused, and leaves it unstamped.
	missing, err := block.BuildBlockRef([]byte("missing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := StampRebuiltStore(ctx, store, []*block.BlockRef{newHead, missing}, nil); err == nil {
		t.Fatal("stamped a root the store does not hold")
	}
	if version, err := readFormatVersion(ctx, store, store_kvkey.NewDefaultKVKey()); err != nil || version != 0 {
		t.Fatalf("format after a refusal: %d, %v", version, err)
	}

	// Stamp the old heads, then the new one in their place.
	if err := StampRebuiltStore(ctx, store, []*block.BlockRef{newHead, oldHead}, nil); err != nil {
		t.Fatal(err)
	}
	if err := StampRebuiltStore(ctx, store, []*block.BlockRef{newHead}, nil); err != nil {
		t.Fatal(err)
	}

	// Open it with frees on, adopt, and collect past the grace period.
	v, clk := openConfVolume(t, store, conf)
	if _, err := v.Adopt(ctx); err != nil {
		t.Fatal(err)
	}
	clk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	clk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireAudit(t, v, 0)
	if held, err := v.GetBucketRoot(ctx, RebuiltRootBucket, "0"); err != nil || !held.EqualsRef(newHead) {
		t.Fatalf("root 0 holds %v, %v", held, err)
	}
	if held, err := v.GetBucketRoot(ctx, RebuiltRootBucket, "1"); err != nil || held != nil {
		t.Fatalf("root 1 holds %v, %v; want nothing", held, err)
	}
	listed, err := v.HasChildLists(ctx, []*block.BlockRef{newHead, shared, oldHead, garbage})
	if err != nil {
		t.Fatal(err)
	}
	if !listed[0] || !listed[1] || listed[2] || listed[3] {
		t.Fatalf("listed after a collection: %v, want only the new head's blocks", listed)
	}

	// An adopted store is no longer a tool's to stamp, nor is it once a switch
	// of its frees returns it to unadopted.
	if err := StampRebuiltStore(ctx, store, []*block.BlockRef{newHead}, nil); !errors.Is(err, ErrRebuiltStoreOwned) {
		t.Fatalf("stamp an adopted store: %v", err)
	}
	for _, frees := range []bool{false, true, false} {
		if _, err := block_gc.SetFrees(ctx, collectorStore{v: v}, frees); err != nil {
			t.Fatal(err)
		}
	}
	if got := livenessAdoption(t, v); got != block_gc.Adoption_ADOPTION_UNADOPTED {
		t.Fatalf("adoption %v after the switch, want unadopted", got)
	}
	if err := StampRebuiltStore(ctx, store, []*block.BlockRef{newHead}, nil); !errors.Is(err, ErrRebuiltStoreOwned) {
		t.Fatalf("stamp a store adopted before: %v", err)
	}
}

// TestCheckRebuildingRefusesOwner checks that a store is no longer a tool's once
// a Volume without a collector has written a root of its own.
func TestCheckRebuildingRefusesOwner(t *testing.T) {
	// Stamp a store of one block.
	ctx := t.Context()
	store := newGuardedStore(t)
	tr := testTree{}
	head := tr.add(t, "head")
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := OpenRecords(tx).PutChildren(ctx, head, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := StampRebuiltStore(ctx, store, []*block.BlockRef{head}, nil); err != nil {
		t.Fatal(err)
	}
	if roots, err := RebuiltRoots(ctx, store); err != nil || len(roots) != 1 || !roots[0].EqualsRef(head) {
		t.Fatalf("stamped roots %v, %v", roots, err)
	}

	// Move an owner's root, as a mounted World does.
	v, _ := openConfVolume(t, store, &store_kvtx.Config{})
	if err := v.SetBucketRoots(ctx, "world", nil, []block.NamedRoot{{Name: "head", Ref: head}}); err != nil {
		t.Fatal(err)
	}
	if err := StampRebuiltStore(ctx, store, []*block.BlockRef{head}, nil); !errors.Is(err, ErrRebuiltStoreOwned) {
		t.Fatalf("stamp a mounted store: %v", err)
	}
}
