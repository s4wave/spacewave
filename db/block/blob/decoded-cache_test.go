package blob

import (
	"bytes"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/sirupsen/logrus"
)

// TestBlobDecodedBlockCacheHitAndIsolation verifies that decoded blob.Blob
// values enter the decoded block cache, hit across transactions without
// re-decoding, and isolate caller mutations via clone-on-lookup.
func TestBlobDecodedBlockCacheHitAndIsolation(t *testing.T) {
	// Store a raw Blob block in a testbed with a scoped decoded block cache.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	tb, err := testbed.NewTestbed(ctx, logrus.NewEntry(log))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cache := block.NewDecodedBlockCache()
	defer cache.Close()
	cachedCtx := block.WithDecodedBlockCache(ctx, cache)

	want := []byte("cached-raw-blob-payload")
	btx, writeCursor := cs.BuildTransactionAtRef(nil, nil)
	if _, err := BuildBlobWithBytes(ctx, want, writeCursor); err != nil {
		t.Fatal(err)
	}
	ref, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	cs.SetRootRef(ref)

	// Record baseline pool counters before reading.
	snap0 := cache.Snapshot()

	// First read through a transaction misses the cache and stores the decoded Blob.
	_, c1 := cs.BuildTransaction(nil)
	got1, err := UnmarshalBlob(cachedCtx, c1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got1.GetRawData(), want) {
		t.Fatalf("first read = %q, want %q", got1.GetRawData(), want)
	}
	snap1 := cache.Snapshot()
	if snap1.Misses-snap0.Misses != 1 || snap1.Stores-snap0.Stores != 1 || snap1.Hits-snap0.Hits != 0 {
		t.Fatalf(
			"after first read: delta hits=%d misses=%d stores=%d, want 0/1/1",
			snap1.Hits-snap0.Hits, snap1.Misses-snap0.Misses, snap1.Stores-snap0.Stores,
		)
	}

	// Mutate the returned blob's RawData in place; the cached entry must stay
	// isolated on the next read.
	got1.RawData[0] ^= 0xff

	// Second read through a fresh transaction hits the decoded cache and sees
	// the original bytes.
	_, c2 := cs.BuildTransaction(nil)
	got2, err := UnmarshalBlob(cachedCtx, c2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got2.GetRawData(), want) {
		t.Fatalf("cached read corrupted = %q, want %q", got2.GetRawData(), want)
	}
	snap2 := cache.Snapshot()
	if snap2.Hits-snap1.Hits != 1 || snap2.Misses != snap1.Misses {
		t.Fatalf(
			"after cache hit: delta hits=%d misses=%d, want 1/0",
			snap2.Hits-snap1.Hits, snap2.Misses-snap1.Misses,
		)
	}
}
