package kvtx

import (
	"errors"
	"strconv"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// stageOverlapRounds is how many overlapping pairs each probe lands, so a
// pair whose two batches both read the stage record before either commits
// comes up reliably.
const stageOverlapRounds = 64

// landPair lands a and b through stage at once and returns their errors.
func landPair(t *testing.T, v *Volume, stage string, a, b []*block.PutBatchEntry) (error, error) {
	// Release both batches together from one barrier.
	t.Helper()
	ctx := t.Context()
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, entries := range [][]*block.PutBatchEntry{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = v.PrepareStagedBlockBatch(ctx, stage, entries)
		}()
	}

	// Wait for both batches to land or refuse.
	close(start)
	wg.Wait()
	return errs[0], errs[1]
}

// TestStageOverlappingReleases lands, through one stage, pairs of batches
// that move one stage root at once: two parents over one child the stage
// holds, and two puts of one block. Each pair's second move must find the
// root as the first left it rather than lose the stage.
func TestStageOverlappingReleases(t *testing.T) {
	// Two parents over one held child release the child's root at once.
	t.Run("two parents over one held child", func(t *testing.T) {
		// Open a stage on a Volume whose collector frees.
		v, _ := newLivenessVolume(t, true)
		ctx := t.Context()
		stage, release, err := v.OpenStage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer release()

		// Hold each child under the stage, then land two parents over it at
		// once, as two spilled puts over one kept block do.
		tr := testTree{}
		for i := range stageOverlapRounds {
			n := strconv.Itoa(i)
			tr.add(t, "C"+n)
			tr.add(t, "P"+n, "C"+n)
			tr.add(t, "Q"+n, "C"+n)
			if _, err := v.PrepareStagedBlockBatch(ctx, stage, tr.entries("C"+n)); err != nil {
				t.Fatal(err)
			}
			errP, errQ := landPair(t, v, stage, tr.entries("P"+n), tr.entries("Q"+n))
			if errP != nil || errQ != nil {
				t.Fatalf("round %d: overlapping parents refused: %v, %v", i, errP, errQ)
			}
		}

		// The stage holds the parents, not the children, and stays usable.
		roots, err := v.StageRoots(ctx, stage)
		if err != nil {
			t.Fatal(err)
		}
		if len(roots) != 2*stageOverlapRounds {
			t.Fatalf("stage holds %d roots, want %d", len(roots), 2*stageOverlapRounds)
		}
		requireStageRootsStored(t, v, stage)
	})

	// Two puts of one block hold its root at once.
	t.Run("two puts of one block", func(t *testing.T) {
		// Open a stage on a Volume whose collector frees.
		v, _ := newLivenessVolume(t, true)
		ctx := t.Context()
		stage, release, err := v.OpenStage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer release()

		// Put each block twice at once, as a spilled put overlapping the
		// kept block's storeUnsynced does.
		tr := testTree{}
		for i := range stageOverlapRounds {
			n := strconv.Itoa(i)
			tr.add(t, "B"+n)
			errA, errB := landPair(t, v, stage, tr.entries("B"+n), tr.entries("B"+n))
			if errA != nil || errB != nil {
				t.Fatalf("round %d: overlapping puts refused: %v, %v", i, errA, errB)
			}
		}

		// The stage holds each block once and stays usable.
		roots, err := v.StageRoots(ctx, stage)
		if err != nil {
			t.Fatal(err)
		}
		if len(roots) != stageOverlapRounds {
			t.Fatalf("stage holds %d roots, want %d", len(roots), stageOverlapRounds)
		}
		requireStageRootsStored(t, v, stage)
	})

	// A root released from outside the stage still loses it.
	t.Run("external release still loses the stage", func(t *testing.T) {
		// Open a stage on a Volume whose collector frees.
		v, _ := newLivenessVolume(t, true)
		ctx := t.Context()
		stage, release, err := v.OpenStage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer release()

		// Hold C under the stage.
		tr := testTree{}
		c := tr.add(t, "C")
		tr.add(t, "P", "C")
		if _, err := v.PrepareStagedBlockBatch(ctx, stage, tr.entries("C")); err != nil {
			t.Fatal(err)
		}

		// Release the stage's root on C from outside the stage, as a
		// collector does for a lapsed lease.
		outside := []block.NamedRoot{{Name: refRootName(stage, c), Previous: c}}
		if err := v.SetBucketRoots(ctx, "", nil, outside); err != nil {
			t.Fatal(err)
		}

		// A parent over C refuses and loses the stage, and so does every
		// later put through it.
		if _, err := v.PrepareStagedBlockBatch(ctx, stage, tr.entries("P")); !errors.Is(err, errStageLost) {
			t.Fatalf("parent over an externally released child: %v, want errStageLost", err)
		}
		tr.add(t, "D")
		if _, err := v.PrepareStagedBlockBatch(ctx, stage, tr.entries("D")); !errors.Is(err, errStageLost) {
			t.Fatalf("put through a lost stage: %v, want errStageLost", err)
		}
	})

	// A released stage still refuses every put.
	t.Run("released stage still refuses", func(t *testing.T) {
		// Open a stage and release it.
		v, _ := newLivenessVolume(t, true)
		ctx := t.Context()
		stage, release, err := v.OpenStage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release()

		// Put a block through the released stage.
		tr := testTree{}
		tr.add(t, "C")
		if _, err := v.PrepareStagedBlockBatch(ctx, stage, tr.entries("C")); !errors.Is(err, block.ErrStageReleased) {
			t.Fatalf("put through a released stage: %v, want ErrStageReleased", err)
		}
	})
}

// requireStageRootsStored fails unless every root the stage's record holds is
// a root the store holds on the same block, so record and table agree.
func requireStageRootsStored(t *testing.T, v *Volume, stage string) {
	// Read the stage's record.
	t.Helper()
	ctx := t.Context()
	roots, err := v.StageRoots(ctx, stage)
	if err != nil {
		t.Fatal(err)
	}

	// Compare each with the store's root of the same name.
	err = v.readRecords(ctx, func(rec *block_gc.Records) error {
		for _, ref := range roots {
			entry, err := rec.GetRoot(ctx, "", refRootName(stage, ref))
			if err != nil {
				return err
			}
			if entry == nil {
				t.Errorf("stage record holds %s the store does not", ref.MarshalString())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
