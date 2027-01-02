package packcopy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy/measurecache"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// TestCopyReadAheadLimit checks that ReadAheadBytes bounds placeOrder.bytes,
// disables extra flush buffering without deadlocking on upload errors or
// cancellation, and leaves the default behavior unchanged when zero.
func TestCopyReadAheadLimit(t *testing.T) {
	t.Run("Bound", func(t *testing.T) {
		// Build a mixed local and remote graph so reads complete out of order.
		ctx := t.Context()
		le := logrus.NewEntry(logrus.New())
		_, client := s3test.New(t)
		g := newPlacementGraph(t, 24, 31, 256)

		// Populate the remote source with all blocks and local cache with half.
		source := block_store_s3.NewPackStore(le, client, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
		defer source.Close()
		var batch []*block.PutBatchEntry
		maxEntry := 0
		for _, b := range g.all {
			entry := &block.PutBatchEntry{Ref: b.ref, Data: b.data, Refs: b.refs, RefsKnown: true}
			batch = append(batch, entry)
			maxEntry = max(maxEntry, entryBytes(&block.StoredBlock{Data: b.data, Refs: b.refs}))
		}
		if _, err := source.PutBlockBatch(ctx, batch); err != nil {
			t.Fatal(err)
		}
		local := []*testBlock{g.root}
		for m, mid := range g.mids {
			local = append(local, mid)
			if m%2 == 0 {
				local = append(local, g.leaves[m]...)
			}
		}
		cache, err := measurecache.Open(ctx, buildTestMeasureDB(t, local...))
		if err != nil {
			t.Fatal(err)
		}
		defer cache.Close()

		// Run the copier with a tight ReadAheadBytes bound.
		const limit = 4096
		target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
		defer target.Close()
		c := newCopier(&Options{
			Roots:          []*block.BlockRef{g.root.ref},
			Target:         target,
			Sources:        []Source{cache, source},
			Proofs:         store_kvtx_inmem.NewStore(),
			Holes:          func(*block.BlockRef, string) error { return nil },
			Reads:          4,
			Uploads:        1,
			ReadAheadBytes: limit,
		})
		if c.order.limit != limit {
			t.Fatalf("order.limit = %d, want %d", c.order.limit, limit)
		}
		if cap(c.flushes) != 0 {
			t.Fatalf("cap(flushes) = %d, want 0", cap(c.flushes))
		}

		// Verify the copy completes and never exceeds limit plus one block.
		res, err := c.run(ctx)
		if err != nil || !res.Complete {
			t.Fatalf("run: %+v, %v", res, err)
		}
		if c.order.peakBytes > limit+maxEntry {
			t.Fatalf("peak order.bytes = %d, want at most %d (limit %d + max block %d)", c.order.peakBytes, limit+maxEntry, limit, maxEntry)
		}
		if c.order.bytes != 0 {
			t.Fatalf("final order.bytes = %d, want 0", c.order.bytes)
		}
	})

	t.Run("DefaultUnchanged", func(t *testing.T) {
		// Verify zero ReadAheadBytes keeps the pack-sized limit and buffered flushes.
		le := logrus.NewEntry(logrus.New())
		_, client := s3test.New(t)
		target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
		defer target.Close()
		c := newCopier(&Options{Target: target})
		wantLimit := max(int(c.limits.Bytes), minPlaceBytes)
		if c.order.limit != wantLimit {
			t.Fatalf("order.limit = %d, want %d", c.order.limit, wantLimit)
		}
		if cap(c.flushes) != 1 {
			t.Fatalf("cap(flushes) = %d, want 1", cap(c.flushes))
		}
	})

	t.Run("ErrorDuringFlush", func(t *testing.T) {
		// Build a source with enough blocks to fill multiple small packs.
		ctx := t.Context()
		le := logrus.NewEntry(logrus.New())
		_, client := s3test.New(t)
		g := newPlacementGraph(t, 8, 8, 256)
		src := newCountingReadSource(g.all, 17)
		target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
		defer target.Close()
		uploadErr := errors.New("test: upload failed")
		bt := &blockingTarget{
			Target:  target,
			blocks:  8,
			started: make(chan struct{}),
			release: make(chan struct{}),
			failErr: uploadErr,
		}

		// Start Copy and wait until pack 1 is uploading and pack 2 stalls at flush.
		done := make(chan error, 1)
		go func() {
			_, err := Copy(ctx, &Options{
				Roots:          []*block.BlockRef{g.root.ref},
				Target:         bt,
				Sources:        []Source{src},
				Proofs:         store_kvtx_inmem.NewStore(),
				Holes:          func(*block.BlockRef, string) error { return nil },
				Reads:          2,
				Uploads:        1,
				ReadAheadBytes: 4096,
			})
			done <- err
		}()
		<-bt.started
		<-src.reached

		// Fail pack 1 and verify Copy returns the error promptly without deadlock.
		close(bt.release)
		select {
		case err := <-done:
			if !errors.Is(err, uploadErr) {
				t.Fatalf("Copy error = %v, want %v", err, uploadErr)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Copy deadlocked after upload error during flush")
		}
	})

	t.Run("CancelDuringFlush", func(t *testing.T) {
		// Build a source with enough blocks to fill multiple small packs.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		le := logrus.NewEntry(logrus.New())
		_, client := s3test.New(t)
		g := newPlacementGraph(t, 8, 8, 256)
		src := newCountingReadSource(g.all, 17)
		target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
		defer target.Close()
		bt := &blockingTarget{
			Target:  target,
			blocks:  8,
			started: make(chan struct{}),
			release: make(chan struct{}),
		}

		// Start Copy and wait until pack 1 is uploading and pack 2 stalls at flush.
		done := make(chan error, 1)
		go func() {
			_, err := Copy(ctx, &Options{
				Roots:          []*block.BlockRef{g.root.ref},
				Target:         bt,
				Sources:        []Source{src},
				Proofs:         store_kvtx_inmem.NewStore(),
				Holes:          func(*block.BlockRef, string) error { return nil },
				Reads:          2,
				Uploads:        1,
				ReadAheadBytes: 4096,
			})
			done <- err
		}()
		<-bt.started
		<-src.reached

		// Cancel ctx while pack 1 is in flight, then release pack 1 and verify exit.
		cancel()
		close(bt.release)
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Copy error = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Copy deadlocked after cancellation during flush")
		}
	})
}
