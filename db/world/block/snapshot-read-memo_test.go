//go:build !js

package world_block_test

import (
	"context"
	"sync"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// snapshotTouches runs fn with a read counter and returns the blocks it
// touched: store reads plus decoded-block cache hits.
func snapshotTouches(ctx context.Context, t *testing.T, fn func(ctx context.Context) error) uint64 {
	t.Helper()
	ctx, counter := block.WithReadCounter(ctx)
	if err := fn(ctx); err != nil {
		t.Fatal(err)
	}
	s := counter.Snapshot()
	return s.BlockReadCount + s.DecodedBlockCacheHitCount
}

// TestSnapshotRepeatLookupsReuseBlocks pins the blocks a repeated object
// lookup and a repeated edge lookup touch inside one read snapshot. The
// snapshot reuses the tree pages its first lookup decoded, so a repeat object
// lookup touches only the object's own record, once for the object and once
// for its root, through the object's private cursor, and a repeat edge lookup
// touches nothing, as inside a write. Without the reuse the repeats touch 6
// and 12 blocks.
func TestSnapshotRepeatLookupsReuseBlocks(t *testing.T) {
	// Open a read snapshot on a seeded World.
	ctx := t.Context()
	tbed, rootRef, err := seedWorld(ctx, 2*worldSeedObjectsPerTx)
	if err != nil {
		t.Fatal(err)
	}
	defer tbed.Release()
	eng, cleanup := openSeededEngine(ctx, t, tbed, rootRef)
	defer cleanup()
	tx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Look up one object and its root, then one edge, twice each.
	key := worldSeedObjectKey(77)
	getObject := func(ctx context.Context) error {
		obj, err := world.MustGetObject(ctx, tx, key)
		if err != nil {
			return err
		}
		defer world.ReleaseObjectState(obj)
		_, _, err = obj.GetRootRef(ctx)
		return err
	}
	lookupEdge := func(ctx context.Context) error {
		quads, err := tx.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(key, worldSeedParentPred, "", ""), 0)
		if err == nil && len(quads) != 1 {
			t.Fatalf("expected one parent edge, found %d", len(quads))
		}
		return err
	}
	firstObject, repeatObject := snapshotTouches(ctx, t, getObject), snapshotTouches(ctx, t, getObject)
	firstEdge, repeatEdge := snapshotTouches(ctx, t, lookupEdge), snapshotTouches(ctx, t, lookupEdge)
	t.Logf("object lookup: first %d, repeat %d; edge lookup: first %d, repeat %d", firstObject, repeatObject, firstEdge, repeatEdge)

	// Require the repeats to reuse the decoded tree pages.
	if firstObject <= 2 || repeatObject != 2 {
		t.Fatalf("object lookup touched %d then %d blocks, want more than 2 then 2", firstObject, repeatObject)
	}
	if firstEdge == 0 || repeatEdge != 0 {
		t.Fatalf("edge lookup touched %d then %d blocks, want some then 0", firstEdge, repeatEdge)
	}
}

// TestSnapshotConcurrentLookups reads one snapshot from several goroutines,
// so the race detector checks the snapshot's shared block memo, and requires
// every reader to see the same objects and edges.
func TestSnapshotConcurrentLookups(t *testing.T) {
	// Open a read snapshot on a seeded World.
	ctx := t.Context()
	tbed, rootRef, err := seedWorld(ctx, 2*worldSeedObjectsPerTx)
	if err != nil {
		t.Fatal(err)
	}
	defer tbed.Release()
	eng, cleanup := openSeededEngine(ctx, t, tbed, rootRef)
	defer cleanup()
	tx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Read overlapping objects and edges from each goroutine.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := range 8 {
		wg.Go(func() {
			for i := range 64 {
				key := worldSeedObjectKey(1 + (g*31+i)%(2*worldSeedObjectsPerTx-1))
				obj, err := world.MustGetObject(ctx, tx, key)
				if err != nil {
					errs <- err
					return
				}
				world.ReleaseObjectState(obj)
				quads, err := tx.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(key, worldSeedParentPred, "", ""), 0)
				if err == nil && len(quads) != 1 {
					err = errors.Errorf("%s has %d parent edges, want 1", key, len(quads))
				}
				if err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)

	// Require every read to succeed.
	for err := range errs {
		t.Fatalf("concurrent snapshot read: %v", err)
	}
}
