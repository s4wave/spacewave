package bucket_lookup

import (
	"bytes"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	"github.com/s4wave/spacewave/db/bucket"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// TestCursorStagingCoversDirectAndTransactionStorePaths checks raw and staged storage stay separate.
func TestCursorStagingCoversDirectAndTransactionStorePaths(t *testing.T) {
	// Construct a cursor whose effective block store buffers destination writes.
	ctx := t.Context()
	raw := block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
	stage := block.NewBufferedStore(ctx, raw)
	cursor := NewCursor(
		ctx, nil, logrus.NewEntry(logrus.New()), nil, raw, nil,
		&bucket.ObjectRef{BucketId: "staged"},
		&bucket.BucketOpArgs{BucketId: "staged", VolumeId: "volume"}, nil,
	)
	cursor.SetTransactionStore(stage)

	// Clone the staged cursor and release the original cursor.
	clone := cursor.Clone()
	cursor.Release()
	defer clone.Release()

	// Verify the clone retains separate bucket identity and staged storage.
	if clone.GetRawBucket() != raw || clone.GetBlockStore() != stage {
		t.Fatal("identity and effective store were conflated")
	}

	// Write a block directly through the staged cursor.
	data := []byte("direct staged block")
	ref, _, err := clone.PutBlock(ctx, data, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Verify the staged block is readable before reaching the raw store.
	got, found, err := clone.GetBlock(ctx, ref)
	if err != nil || !found || !bytes.Equal(got, data) {
		t.Fatalf("read: %v %v", found, err)
	}
	if found, err := raw.GetBlockExists(ctx, ref); err != nil || found {
		t.Fatalf("direct write escaped staging: %v %v", found, err)
	}

	// Raw cursor operations must not expose bytes held only in staging.
	if found, err := clone.HasStoredBlock(ctx, ref); err != nil || found {
		t.Fatalf("raw cursor read exposed staging: %v %v", found, err)
	}
	if stored, err := clone.GetStoredBlock(ctx, ref); err != nil || stored != nil {
		t.Fatalf("raw stored block exposed staging: %v %v", stored, err)
	}

	// Write an example through a staged block transaction.
	tx, cs := clone.BuildTransactionAtRef(nil, nil)
	cs.SetBlock(block_mock.NewExample("transaction staged"), true)
	root, _, err := tx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	// Verify transaction writes remain absent from the raw store.
	if found, err := raw.GetBlockExists(ctx, root); err != nil || found {
		t.Fatalf("transaction escaped staging: %v %v", found, err)
	}

	// Publish the pending staged batch to the raw store.
	batch, err := stage.TakePending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.PutBlockBatch(ctx, batch.Entries); err != nil {
		batch.Complete(err)
		t.Fatal(err)
	}
	batch.Complete(nil)

	// Raw stored reads expose the bytes once the staged batch is published.
	stored, err := clone.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil || !bytes.Equal(stored.Data, data) {
		t.Fatalf("raw stored block after publication: %v %v", stored, err)
	}

	// Verify batch publication makes the transaction root durable.
	if found, err := clone.HasStoredBlock(ctx, root); err != nil || !found {
		t.Fatalf("publication missing: %v %v", found, err)
	}
}

// embeddedPages wraps a PendingStore by embedding it, as a Space replay's stage
// does.
type embeddedPages struct {
	*block.PendingStore
}

// TestStageCopySkipsNoKeptBlock checks that a copy into a cursor built over a
// PendingStore, or over a wrapper of one, proves skipped blocks against the
// store beneath it. A block another transaction's stage only keeps in memory
// reads as present through the PendingStore, so a proof against it would skip
// the block, and the copied root would vanish when that transaction is
// discarded and swept while the copy's stage is still open.
func TestStageCopySkipsNoKeptBlock(t *testing.T) {
	bases := []struct {
		name string
		wrap func(*block.PendingStore) bucket.BucketOps
	}{
		{"pending store", func(p *block.PendingStore) bucket.BucketOps { return p }},
		{"embedded pending store", func(p *block.PendingStore) bucket.BucketOps { return embeddedPages{p} }},
		{"read-only view", func(p *block.PendingStore) bucket.BucketOps { return block.NewReadOnlyStore(p) }},
	}
	for _, base := range bases {
		t.Run(base.name, func(t *testing.T) {
			testStageCopySkipsNoKeptBlock(t, base.wrap)
		})
	}
}

// testStageCopySkipsNoKeptBlock runs TestStageCopySkipsNoKeptBlock over the
// base store wrap builds around the pages.
func testStageCopySkipsNoKeptBlock(t *testing.T, wrap func(*block.PendingStore) bucket.BucketOps) {
	// Build a cursor over a PendingStore whose inner store holds no roots,
	// as a Space World's cursor over its pages is.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	raw := block_mock.NewRefStore(nil)
	pages := block.NewPendingStore(raw, 1<<20)
	pages.SetKeepStaged(true)
	opArgs := &bucket.BucketOpArgs{BucketId: "space"}
	cursor := NewCursor(ctx, nil, le, nil, wrap(pages), nil, &bucket.ObjectRef{BucketId: "space"}, opArgs, nil)
	defer cursor.Release()

	// A cursor rebuilt over the base store, as the release encoder builds
	// one, proves against the same stored view.
	rebuilt := NewCursor(ctx, nil, le, nil, cursor.GetBaseStore(), nil, &bucket.ObjectRef{BucketId: "space"}, opArgs, nil)
	defer rebuilt.Release()

	// Transaction A keeps block X under its stage, not yet stored.
	data := []byte("kept by another transaction")
	stageA, releaseA, err := pages.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	x, _, err := stageA.PutBlock(ctx, data, &block.PutOpts{RefsKnown: true})
	if err != nil {
		releaseA()
		t.Fatal(err)
	}
	for _, c := range []*Cursor{cursor, rebuilt} {
		if found, err := c.HasStoredBlock(ctx, x); err != nil || found {
			releaseA()
			t.Fatalf("kept block reported as stored: %v %v", found, err)
		}
	}

	// Copy X from a source into the cursor under the copy's stage B.
	src := block_mock.NewRefStore(nil)
	if _, _, err := src.PutBlock(ctx, data, &block.PutOpts{RefsKnown: true}); err != nil {
		releaseA()
		t.Fatal(err)
	}
	stageB, releaseB, err := pages.OpenStage(ctx)
	if err != nil {
		releaseA()
		t.Fatal(err)
	}
	defer releaseB()
	cursor.SetTransactionStore(stageB)
	c := block.NewStageCopy(cursor.GetRawBucket(), cursor.GetBlockStore(), false)
	if err := c.Copy(ctx, src, x, block.GraphCopyOptions{Forget: true}); err != nil {
		releaseA()
		t.Fatal(err)
	}
	if err := c.Flush(ctx); err != nil {
		releaseA()
		t.Fatal(err)
	}

	// Discard transaction A and sweep the blocks no live root reaches.
	releaseA()
	pages.Sweep(nil, pages.SweepMark())

	// Stage B is still open, so the copied root must still read.
	if found, err := cursor.GetBlockStore().GetBlockExists(ctx, x); err != nil || !found {
		t.Fatalf("copied root %s is gone while the copy's stage B is still open: %v", x.MarshalString(), err)
	}
}
