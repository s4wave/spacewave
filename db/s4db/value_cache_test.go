package s4db

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// TestExternalValueCacheHitsAndOwnership verifies that repeated foreground
// external value reads hit blockCache without re-reading storage, and that
// mutating a returned slice never corrupts cached bytes.
func TestExternalValueCacheHitsAndOwnership(t *testing.T) {
	// Open a file-backed s4db with an explicit small cache budget.
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "valcache.s4wave")
	db := openTest(t, path, Options{CacheBytes: 2 << 20, memtable: 64 << 10})
	defer db.Close()

	// Write an external value (> inlineMax).
	key := []byte("obj/ext-1")
	want := bytes.Repeat([]byte("abcdefgh"), 512) // 4 KiB
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, key, want); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Warm the external value and mutate the returned slice to verify ownership isolation.
	rtx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := rtx.Get(ctx, key)
	rtx.Discard()
	if err != nil || !found || !bytes.Equal(got, want) {
		t.Fatalf("warm Get = (%d, %v, %v), want %d bytes", len(got), found, err, len(want))
	}
	got[0] ^= 0xff
	got[len(got)-1] ^= 0xff

	// Subsequent reads must hit blockCache with zero new checked value reads.
	before := db.HandleReadStats()
	beforeCache := db.runs.cache.stats()
	for i := range 5 {
		rtx, err := db.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		got, found, err := rtx.Get(ctx, key)
		rtx.Discard()
		if err != nil || !found || !bytes.Equal(got, want) {
			t.Fatalf("hit %d: Get mismatch found=%v err=%v", i, found, err)
		}
		got[0] ^= 0xaa
	}
	after := db.HandleReadStats()
	if after.CheckedValueReads != before.CheckedValueReads {
		t.Fatalf("checked value reads increased from %d to %d on cache hits", before.CheckedValueReads, after.CheckedValueReads)
	}
	if after.ValueCacheHits < before.ValueCacheHits+5 {
		t.Fatalf("value cache hits = %d -> %d, want +5", before.ValueCacheHits, after.ValueCacheHits)
	}

	// The cache's own counters, which debug cache-stats reports, see the same
	// hits and no new misses.
	afterCache := db.runs.cache.stats()
	if afterCache.ValueHits != beforeCache.ValueHits+5 || afterCache.ValueMisses != beforeCache.ValueMisses {
		t.Fatalf("cache value hits/misses = %d/%d -> %d/%d, want +5/+0", beforeCache.ValueHits, beforeCache.ValueMisses, afterCache.ValueHits, afterCache.ValueMisses)
	}
	if beforeCache.ValueMisses == 0 {
		t.Fatal("warm read did not count a value miss")
	}
}

// TestExternalValueCacheBackgroundBypassAndDeletion verifies that background
// reads do not admit values into blockCache, deleted keys never resurrect, and
// oversized values do not evict hot run metadata.
func TestExternalValueCacheBackgroundBypassAndDeletion(t *testing.T) {
	// Open a DB with a tight 512 KiB cache budget.
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bg-del.s4wave")
	db := openTest(t, path, Options{CacheBytes: 512 << 10, memtable: 64 << 10})
	defer db.Close()

	// Write normal and oversized (> 64 KiB) external values.
	normalKey := []byte("obj/normal")
	normalVal := bytes.Repeat([]byte("N"), 4<<10)
	bigKey := []byte("obj/oversized")
	bigVal := bytes.Repeat([]byte("B"), 128<<10)
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, normalKey, normalVal); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Set(ctx, bigKey, bigVal); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// A background read must not admit normalKey into blockCache.
	bgCtx := block.WithBackground(ctx)
	bgTx, err := db.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := bgTx.Get(bgCtx, normalKey)
	bgTx.Discard()
	if err != nil || !found || !bytes.Equal(got, normalVal) {
		t.Fatalf("background Get failed: found=%v err=%v", found, err)
	}
	beforeFg := db.HandleReadStats()
	fgTx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err = fgTx.Get(ctx, normalKey)
	fgTx.Discard()
	if err != nil || !found || !bytes.Equal(got, normalVal) {
		t.Fatalf("foreground Get failed: found=%v err=%v", found, err)
	}
	afterFg := db.HandleReadStats()
	if afterFg.CheckedValueReads != beforeFg.CheckedValueReads+1 {
		t.Fatalf("background read polluted value cache: checked reads %d -> %d", beforeFg.CheckedValueReads, afterFg.CheckedValueReads)
	}

	// Oversized values must never enter blockCache.
	beforeBig := db.HandleReadStats()
	for range 2 {
		rtx, err := db.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		v, ok, err := rtx.Get(ctx, bigKey)
		rtx.Discard()
		if err != nil || !ok || !bytes.Equal(v, bigVal) {
			t.Fatalf("big Get failed: ok=%v err=%v", ok, err)
		}
	}
	afterBig := db.HandleReadStats()
	if afterBig.CheckedValueReads != beforeBig.CheckedValueReads+2 {
		t.Fatalf("oversized value entered cache: checked reads %d -> %d", beforeBig.CheckedValueReads, afterBig.CheckedValueReads)
	}

	// Deleting normalKey must never resurrect the cached value bytes.
	wtx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := wtx.Delete(ctx, normalKey); err != nil {
		wtx.Discard()
		t.Fatal(err)
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rtx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_, found, err = rtx.Get(ctx, normalKey)
	rtx.Discard()
	if err != nil || found {
		t.Fatalf("deleted key resurrected: found=%v err=%v", found, err)
	}
}

// TestExternalValueCacheInvalidationOnCleanAndClose checks that sealing/freeing
// value chunks and closing a handle drop cached external values cleanly, and
// that corrupt bytes on disk fail checksum and are never cached.
func TestExternalValueCacheInvalidationOnCleanAndClose(t *testing.T) {
	// Populate a shared-cache DB and cache an external value.
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "close-clean.s4wave")
	db := openTest(t, path, Options{memtable: 64 << 10})
	key := []byte("obj/k1")
	val := bytes.Repeat([]byte("X"), 4<<10)
	wtx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := wtx.Set(ctx, key, val); err != nil {
		wtx.Discard()
		t.Fatal(err)
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rtx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := rtx.Get(ctx, key); err != nil || !ok {
		rtx.Discard()
		t.Fatalf("Get failed: ok=%v err=%v", ok, err)
	}
	rtx.Discard()

	// Verify forgetValueChunks removes cached entries for that chunk.
	st, stripe := db.acquire()
	v, ok, err := db.lookup(st, key)
	db.release(st, stripe)
	if err != nil || !ok || !v.isRef() {
		t.Fatalf("lookup ref failed: ok=%v ref=%v err=%v", ok, v.isRef(), err)
	}
	chunk := chunkOf(v.ref.off)
	db.runs.forgetValueChunks([]uint64{chunk})
	k := cacheKey{db: db.runs.db, run: valueChunkRunBit | chunk, off: v.ref.off}
	if got := db.runs.cache.getChecked(k, v.ref.n, v.ref.crc); got != nil {
		t.Fatal("forgetValueChunks left cached external value behind")
	}

	// Re-cache, then close handle and confirm zero entries remain for db.runs.db.
	rtx, err = db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = rtx.Get(ctx, key)
	rtx.Discard()
	dbID := db.runs.db
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Count what the shared cache still holds for the closed handle.
	remaining := 0
	for k := range heldItems(sharedCache()) {
		if k.db == dbID {
			remaining++
		}
	}
	if remaining != 0 {
		t.Fatalf("Close left %d cached entries in sharedCache", remaining)
	}

	// Corrupt the external value byte on disk, reopen, and verify ErrCorrupt.
	db2 := openTest(t, path, Options{CacheBytes: 1 << 20, memtable: 64 << 10})
	defer db2.Close()
	buf := make([]byte, 1)
	if _, err := db2.s.ReadAt(buf, fileOff(v.ref.off)); err != nil {
		t.Fatal(err)
	}
	buf[0] ^= 0xff
	if _, err := db2.s.WriteAt(buf, fileOff(v.ref.off)); err != nil {
		t.Fatal(err)
	}
	rtx2, err := db2.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = rtx2.Get(ctx, key)
	rtx2.Discard()
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corrupted external value returned %v, want ErrCorrupt", err)
	}
}

// TestExternalValueCacheConcurrentRace exercises concurrent foreground and
// background Get/GetBatch readers alongside writers under -race.
func TestExternalValueCacheConcurrentRace(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "race.s4wave")
	db := openTest(t, path, Options{CacheBytes: 256 << 10, memtable: 64 << 10})
	defer db.Close()

	// Seed 64 external values.
	const nKeys = 64
	keys := make([][]byte, nKeys)
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := range nKeys {
		keys[i] = fmt.Appendf(nil, "race/k/%03d", i)
		val := bytes.Repeat([]byte{byte(i + 1)}, 2<<10)
		if err := tx.Set(ctx, keys[i], val); err != nil {
			tx.Discard()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Run parallel foreground readers, background readers, and updaters.
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for worker := range 4 {
		wg.Go(func() {
			rctx := ctx
			if worker == 3 {
				rctx = block.WithBackground(ctx)
			}
			for range 25 {
				rtx, err := db.NewTransaction(rctx, false)
				if err != nil {
					errCh <- err
					return
				}
				vals, found, err := rtx.(*Tx).GetBatch(rctx, keys[:16])
				rtx.Discard()
				if err != nil {
					errCh <- err
					return
				}
				for i, ok := range found {
					if !ok || len(vals[i]) != 2<<10 {
						errCh <- fmt.Errorf("unexpected value for %d: ok=%v len=%d", i, ok, len(vals[i]))
						return
					}
					vals[i][0] ^= 0xff
				}
			}
		})
	}
	wg.Go(func() {
		for round := range 10 {
			wtx, err := db.NewTransaction(ctx, true)
			if err != nil {
				errCh <- err
				return
			}
			idx := round % 16
			val := bytes.Repeat([]byte{byte(idx + round + 1)}, 2<<10)
			if err := wtx.Set(ctx, keys[idx], val); err != nil {
				wtx.Discard()
				errCh <- err
				return
			}
			if err := wtx.Commit(ctx); err != nil {
				errCh <- err
				return
			}
		}
	})
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// TestExternalValueCacheLargeSecondTouch verifies that values above 64 KiB
// stay rejected on small <= 2 MiB caches, and on larger caches admit only on a
// second touch via valueGhost so one-shot large reads do not pollute the cache
// while repeated hot large blocks (such as 776 KiB blobs) hit in memory.
func TestExternalValueCacheLargeSecondTouch(t *testing.T) {
	// Open a small 2 MiB cache that must keep the 64 KiB ceiling.
	ctx := context.Background()
	smallDB := openTest(t, filepath.Join(t.TempDir(), "small.s4wave"), Options{CacheBytes: 2 << 20, memtable: 64 << 10})
	defer smallDB.Close()

	// Write a 128 KiB external value into the small-cache database.
	key := []byte("obj/large-776k")
	val128 := bytes.Repeat([]byte("L"), 128<<10)
	wtx, err := smallDB.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := wtx.Set(ctx, key, val128); err != nil {
		wtx.Discard()
		t.Fatal(err)
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Read three times on the 2 MiB cache and confirm zero hits.
	for range 3 {
		rtx, err := smallDB.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		got, found, err := rtx.Get(ctx, key)
		rtx.Discard()
		if err != nil || !found || !bytes.Equal(got, val128) {
			t.Fatalf("small cache Get mismatch found=%v err=%v", found, err)
		}
	}
	if got := smallDB.HandleReadStats().ValueCacheHits; got != 0 {
		t.Fatalf("small 2 MiB cache admitted >64 KiB value: hits=%d", got)
	}

	// Open a 32 MiB cache (budget/32 = 1 MiB) and seed two 776 KiB values.
	largeDB := openTest(t, filepath.Join(t.TempDir(), "large.s4wave"), Options{CacheBytes: 32 << 20, memtable: 64 << 10})
	defer largeDB.Close()
	val776 := bytes.Repeat([]byte("H"), 776<<10)
	oneShotKey := []byte("obj/oneshot-776k")

	// Commit both 776 KiB values in one write transaction.
	wtx2, err := largeDB.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := wtx2.Set(ctx, key, val776); err != nil {
		wtx2.Discard()
		t.Fatal(err)
	}
	if err := wtx2.Set(ctx, oneShotKey, val776); err != nil {
		wtx2.Discard()
		t.Fatal(err)
	}
	if err := wtx2.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Touch 1 of both keys must miss and only record valueGhost (no admission).
	readOnce := func(k []byte) []byte {
		rtx, err := largeDB.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		got, found, err := rtx.Get(ctx, k)
		rtx.Discard()
		if err != nil || !found || len(got) != len(val776) {
			t.Fatalf("Get(%q) mismatch found=%v len=%d err=%v", k, found, len(got), err)
		}
		return got
	}
	readOnce(oneShotKey)
	readOnce(key)
	if st := largeDB.runs.cache.stats(); st.Bytes != 0 {
		t.Fatalf("one-shot 776 KiB reads admitted into cache: bytes=%d", st.Bytes)
	}

	// Touch 2 of the hot key admits it via valueGhost; touches 3..5 hit in RAM.
	got2 := readOnce(key)
	got2[0] ^= 0xff
	before := largeDB.HandleReadStats()
	for range 3 {
		got := readOnce(key)
		if !bytes.Equal(got, val776) {
			t.Fatal("cached 776 KiB value corrupted by caller mutation")
		}
		got[len(got)-1] ^= 0xaa
	}
	after := largeDB.HandleReadStats()
	if after.CheckedValueReads != before.CheckedValueReads {
		t.Fatalf("checked value reads rose %d -> %d on hot 776 KiB cache hits", before.CheckedValueReads, after.CheckedValueReads)
	}
	if after.ValueCacheHits != before.ValueCacheHits+3 {
		t.Fatalf("value cache hits = %d -> %d, want +3", before.ValueCacheHits, after.ValueCacheHits)
	}
}
