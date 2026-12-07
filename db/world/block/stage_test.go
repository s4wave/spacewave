//go:build !js && !wasip1

package world_block

import (
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
)

// stageBody writes a body block through the stage and returns its object ref.
func stageBody(t *testing.T, stage world.WorldStage, msg string) *bucket.ObjectRef {
	// Build a storage cursor whose writes the stage owns.
	t.Helper()
	ctx := t.Context()
	c, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()

	// Write the body and point the cursor's ref at it.
	btx, bcs := c.BuildTransaction(nil)
	bcs.SetBlock(block_mock.NewExample(msg), true)
	body, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	ref := c.GetRef().Clone()
	ref.RootRef = body
	return ref
}

// TestStageWorldStateReclaimsUnadoptedBuild checks that a stage keeps its
// builds until release, after which only the build a commit adopted remains.
func TestStageWorldStateReclaimsUnadoptedBuild(t *testing.T) {
	// Stage two builds on the coordinated engine.
	f := newVolumeFixture(t)
	ctx := t.Context()
	store := f.engine.writeBlockStore
	stage, err := f.engine.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kept := stageBody(t, stage, "kept")
	dropped := stageBody(t, stage, "dropped")
	collect := func(want map[*block.BlockRef]bool) {
		t.Helper()
		f.collect(t)
		for ref, exists := range want {
			if found, err := store.GetBlockExists(ctx, ref); err != nil || found != exists {
				t.Fatalf("block %s want=%v found=%v err=%v", ref.MarshalString(), exists, found, err)
			}
		}
	}

	// The open stage keeps both builds through a sweep.
	collect(map[*block.BlockRef]bool{kept.GetRootRef(): true, dropped.GetRootRef(): true})

	// Adopt one build, then release the stage.
	w := fixtureWriter(t, f.engine)
	obj, err := w.CreateObject(ctx, "object", kept)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	stage.Release()

	// A later commit must not publish the unadopted build either.
	w = fixtureWriter(t, f.engine)
	other, err := w.CreateObject(ctx, "other", nil)
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(other)
	if err := w.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	collect(map[*block.BlockRef]bool{kept.GetRootRef(): true, dropped.GetRootRef(): false})

	// The released stage rejects further writes.
	c, err := stage.BuildStorageCursor(ctx)
	if err == nil {
		c.Release()
		t.Fatal("released stage built a cursor")
	}
}

// TestStagedCursorCopiesKeptBlocks checks that a copy out of a staged cursor
// reads the blocks the stage keeps in memory, which the raw bucket lacks, and
// that the copy a commit references survives the stage's release.
func TestStagedCursorCopiesKeptBlocks(t *testing.T) {
	// Stage a small body, which the PendingStore keeps in memory.
	f := newVolumeFixture(t)
	ctx := t.Context()
	stage, err := f.engine.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ref := stageBody(t, stage, "kept")
	if found, err := f.store.GetBlockExists(ctx, ref.GetRootRef()); err != nil || found {
		t.Fatalf("staged body in the raw bucket: found=%v err=%v", found, err)
	}

	// Open the staged body and a destination in another bucket.
	const destBucketID = "staged-copy-dest"
	if _, _, _, err := f.tb.Volume.ApplyBucketConfig(ctx, &bucket.Config{Id: destBucketID, Rev: 1}); err != nil {
		t.Fatal(err)
	}
	src, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Release()
	src.SetRootRef(ref.GetRootRef())
	dest, err := src.FollowRef(ctx, &bucket.ObjectRef{BucketId: destBucketID})
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Release()

	// The copy reads the kept body and stores it in the destination.
	out, err := bucket_lookup.CopyObjectToBucket(ctx, dest, src, block_mock.NewExampleBlock, 1, false, nil)
	if err != nil {
		t.Fatalf("copy a kept block out of a staged cursor: %v", err)
	}
	if found, err := dest.GetBlockStore().GetBlockExists(ctx, out.GetRootRef()); err != nil || !found {
		t.Fatalf("copied body in the destination: found=%v err=%v", found, err)
	}

	// Land a root in the destination bucket that references the copy, as a
	// World there would commit it, then release the stage. A World holds only
	// blocks of its own bucket, so the root lands in the destination's.
	root := []block.NamedRoot{{Name: "copied", Ref: out.GetRootRef()}}
	if err := dest.GetRawBucket().SetRoots(ctx, nil, root); err != nil {
		t.Fatal(err)
	}
	stage.Release()

	// The committed copy stays stored through a collection.
	f.collect(t)
	if found, err := dest.HasStoredBlock(ctx, out.GetRootRef()); err != nil || !found {
		t.Fatalf("committed copy after its stage's release: found=%v err=%v", found, err)
	}
}

// TestAccessObjectStateReclaimsReplayedBuild checks that a publishing object
// access stages its builds, so a build replayed after a conflict and a write
// the published root never references are both reclaimed.
func TestAccessObjectStateReclaimsReplayedBuild(t *testing.T) {
	// Create the object on the engine World state.
	f := newVolumeFixture(t)
	ctx := t.Context()
	ws := world.NewEngineWorldState(f.engine, true)
	obj, err := ws.CreateObject(ctx, "object", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)

	// Write a stray block on each attempt and conflict with the first.
	var strays []*block.BlockRef
	outRef, _, err := world.AccessObjectState(ctx, obj, true, func(bcs *block.Cursor) error {
		// Write this attempt's stray block.
		store, _ := bcs.GetBlockStore()
		stray, _, err := store.PutBlock(ctx, []byte("stray "+strconv.Itoa(len(strays))), &block.PutOpts{RefsKnown: true})
		if err != nil {
			return err
		}
		strays = append(strays, stray)

		// Move the revision on the first attempt to force a replay.
		if len(strays) == 1 {
			if _, err := obj.IncrementRev(ctx); err != nil {
				return err
			}
		}

		// Publish a new object root.
		bcs.SetBlock(block_mock.NewExample("published"), true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(strays) != 2 {
		t.Fatalf("expected one replay, got %d attempts", len(strays))
	}

	// The last attempt's stage still held its stray when the publishing turn
	// swept the kept blocks, so a later commit's sweep forgets it, as a stage
	// released without a commit waits for the next one. The collection frees
	// a stray a stage stored in the Volume instead.
	other, err := ws.CreateObject(ctx, "other", nil)
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(other)

	// Only the published root survives the sweep and a collection.
	f.collect(t)
	want := map[*block.BlockRef]bool{outRef.GetRootRef(): true, strays[0]: false, strays[1]: false}
	for ref, exists := range want {
		if found, err := f.engine.writeBlockStore.GetBlockExists(ctx, ref); err != nil || found != exists {
			t.Fatalf("block %s want=%v found=%v err=%v", ref.MarshalString(), exists, found, err)
		}
	}
}
