package block_store_s3

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile/writer"
	"github.com/sirupsen/logrus"
)

// TestPackStoreMaxPackBytes checks a store with a raised ceiling: its batches
// hold half the ceiling, it writes one packfile past the 63 MiB default, and
// the blocks read back, while a store at the default ceiling refuses the same
// batch.
func TestPackStoreMaxPackBytes(t *testing.T) {
	ctx := t.Context()
	_, client := newFakeBucket(t, nil)
	const ceiling = 256 << 20
	big := NewPackStore(logrus.NewEntry(logrus.New()), client, "bucket", "big/", &PackStoreOptions{
		KeepPacks:    true,
		MaxPackBytes: ceiling,
	})
	t.Cleanup(big.Close)
	if limits := big.GetBatchLimits(); limits.Bytes != ceiling/2 {
		t.Fatalf("batch bytes = %d, want %d", limits.Bytes, ceiling/2)
	}

	// A batch of 72 MiB of incompressible blocks.
	var entries []*block.PutBatchEntry
	for range 72 {
		data := make([]byte, 1<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, &block.PutBatchEntry{Ref: ref, Data: data})
	}

	// The default store refuses it.
	if _, err := newTestPackStore(t, client).PutBlockBatch(ctx, entries); err == nil {
		t.Fatal("default store wrote a packfile past its ceiling")
	}

	// The raised store writes one packfile past the default ceiling and
	// reads it back.
	if _, err := big.PutBlockBatch(ctx, entries); err != nil {
		t.Fatal(err)
	}
	var sizes []int64
	if err := client.ListObjects(ctx, "bucket", "big/"+packDir, func(_ string, size int64) error {
		sizes = append(sizes, size)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 1 || sizes[0] <= writer.DefaultMaxPackBytes {
		t.Fatalf("pack sizes = %v, want one past the default ceiling", sizes)
	}
	reopened := NewPackStore(logrus.NewEntry(logrus.New()), client, "bucket", "big/", &PackStoreOptions{KeepPacks: true})
	t.Cleanup(reopened.Close)
	for _, e := range entries {
		data, found, err := reopened.GetBlock(ctx, e.Ref)
		if err != nil || !found || len(data) != len(e.Data) {
			t.Fatalf("read back = %d bytes, %v, %v", len(data), found, err)
		}
	}
}

// TestPackStoreCompactsUnderLowCeiling checks that the cleaner's small-pack
// selector weighs packfiles against a lowered ceiling: 64 packfiles of 7 KiB
// merge into packfiles that fit a 64 KiB ceiling, and every block reads back.
func TestPackStoreCompactsUnderLowCeiling(t *testing.T) {
	ctx := t.Context()
	prev := SwapReclaimMode(ReclaimContinuous)
	t.Cleanup(func() { SetReclaimMode(prev) })
	_, client := newFakeBucket(t, nil)
	const ceiling = 64 << 10
	kv := newIndexKV(t, "memory")
	store := NewPackStore(logrus.NewEntry(logrus.New()), client, "bucket", "low/", &PackStoreOptions{
		MaxPackBytes: ceiling,
		Index:        kv,
		SoleWriter:   true,
	})
	t.Cleanup(store.Close)
	store.cleaner.policy.minAge = 0
	store.cleaner.retireDwell = 0
	store.cleaner.purgeRetention = 0
	store.cleaner.minReqInterval = 0

	// Write 64 one-block packfiles of incompressible data.
	var entries []*block.PutBatchEntry
	for range 64 {
		data := make([]byte, 7<<10)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		entry := &block.PutBatchEntry{Ref: ref, Data: data}
		if _, err := store.PutBlockBatch(ctx, []*block.PutBatchEntry{entry}); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}

	// Compact through the continuous cleaner, then check every packfile fits
	// and every block reads back.
	allLive := func(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
		out := make([]bool, len(refs))
		for i := range out {
			out[i] = true
		}
		return out, nil
	}
	now := time.Now()
	for range 12 {
		if err := store.continuousStep(ctx, allLive, now); err != nil {
			t.Fatal(err)
		}
	}
	var sizes []int64
	if err := client.ListObjects(ctx, "bucket", "low/"+packDir, func(_ string, size int64) error {
		sizes = append(sizes, size)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(sizes) >= len(entries) {
		t.Fatalf("compaction left %d packfiles", len(sizes))
	}
	for _, size := range sizes {
		if size > ceiling {
			t.Fatalf("packfile of %d bytes exceeds the %d byte ceiling", size, ceiling)
		}
	}
	for _, e := range entries {
		data, found, err := store.GetBlock(ctx, e.Ref)
		if err != nil || !found || len(data) != len(e.Data) {
			t.Fatalf("read back = %d bytes, %v, %v", len(data), found, err)
		}
	}
}
