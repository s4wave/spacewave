//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// TestBGBlockCacheLifetimeAndBounds verifies hard byte budgets, oversized
// bypass, second-touch scattered protection, non-aliasing with writable
// sc.block, corruption isolation, and explicit release on clear.
func TestBGBlockCacheLifetimeAndBounds(t *testing.T) {
	// Create a backing file with distinct verified blocks and one corrupt block.
	f, err := os.CreateTemp(t.TempDir(), "bgcache")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	good1 := bytes.Repeat([]byte("A"), 4096)
	good2 := bytes.Repeat([]byte("B"), 4096)
	oversized := bytes.Repeat([]byte("O"), 8192)
	bad := bytes.Repeat([]byte("X"), 4096)
	raw := slicesConcat(good1, good2, oversized, bad)
	if _, err := f.Write(raw); err != nil {
		t.Fatal(err)
	}
	rc := &readCounter{storage: &osFile{File: f}}
	fgCache := newBlockCache(1 << 20)
	rr := &runReader{src: &runs{s: rc, cache: fgCache, db: 7}, meta: runMeta{id: 3}}
	at1 := ref{off: 0, n: uint32(len(good1)), crc: checksum(good1)}
	at2 := ref{off: uint64(len(good1)), n: uint32(len(good2)), crc: checksum(good2)}
	atOver := ref{off: uint64(len(good1) + len(good2)), n: uint32(len(oversized)), crc: checksum(oversized)}
	atBad := ref{off: uint64(len(good1) + len(good2) + len(oversized)), n: uint32(len(bad)), crc: checksum(bad) ^ 1}

	// Configure a 16 KiB budget (max single admitted block = 4 KiB).
	bg := newBGBlockCache(16 << 10)
	sc := borrowScratch()
	sc.bgCache = bg
	defer returnScratch(sc)

	// First touch of at1 uses sc.block (zero cache admission); second touch after
	// switching away admits at1; third touch hits bgBlockCache with zero file reads.
	b, err := rr.pointBlock(at1, sc)
	if err != nil || !bytes.Equal(b, good1) || rc.reads.Load() != 1 {
		t.Fatalf("first touch at1: err=%v reads=%d", err, rc.reads.Load())
	}
	if len(bg.entries) != 0 {
		t.Fatalf("first touch admitted %d entries, want 0 (second-touch filter)", len(bg.entries))
	}
	b, err = rr.pointBlock(at2, sc)
	if err != nil || !bytes.Equal(b, good2) || rc.reads.Load() != 2 {
		t.Fatalf("first touch at2: err=%v reads=%d", err, rc.reads.Load())
	}
	b, err = rr.pointBlock(at1, sc)
	if err != nil || !bytes.Equal(b, good1) || rc.reads.Load() != 3 {
		t.Fatalf("second touch at1: err=%v reads=%d", err, rc.reads.Load())
	}
	if len(bg.entries) != 1 || bg.bytes+bg.freeBytes > bg.budget {
		t.Fatalf("after second touch: entries=%d bytes=%d free=%d budget=%d", len(bg.entries), bg.bytes, bg.freeBytes, bg.budget)
	}
	cachedSlice := b

	// Switch to at2 (admitted on 2nd touch), then hit at1 from bgBlockCache without I/O.
	if _, err := rr.pointBlock(at2, sc); err != nil || rc.reads.Load() != 4 {
		t.Fatalf("second touch at2: err=%v reads=%d", err, rc.reads.Load())
	}
	b, err = rr.pointBlock(at1, sc)
	if err != nil || !bytes.Equal(b, good1) || rc.reads.Load() != 4 {
		t.Fatalf("third touch at1 should hit bgCache: err=%v reads=%d", err, rc.reads.Load())
	}

	// Oversized reads (> budget/4) bypass bgBlockCache even on repeated touches.
	if b, err := rr.pointBlock(atOver, sc); err != nil || !bytes.Equal(b, oversized) {
		t.Fatalf("oversized first touch: err=%v", err)
	}
	if _, err := rr.pointBlock(at1, sc); err != nil {
		t.Fatalf("switch back to at1: err=%v", err)
	}
	if b, err := rr.pointBlock(atOver, sc); err != nil || !bytes.Equal(b, oversized) {
		t.Fatalf("oversized second touch: err=%v", err)
	}
	if _, ok := bg.entries[bgBlockKey{db: rr.src.db, run: rr.meta.id, at: atOver}]; ok {
		t.Fatal("oversized block entered bgBlockCache")
	}

	// A corrupt read overwrites sc.block only and never corrupts cached bytes or caches itself.
	if _, err := rr.pointBlock(atBad, sc); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corrupt block err = %v, want ErrCorrupt", err)
	}
	if !bytes.Equal(cachedSlice, good1) {
		t.Fatal("corrupt read overwrote cached bgBlockCache slice")
	}
	if _, ok := bg.entries[bgBlockKey{db: rr.src.db, run: rr.meta.id, at: atBad}]; ok {
		t.Fatal("corrupt block entered bgBlockCache")
	}

	// Background reads must never insert into foreground blockCache.
	fgCount := 0
	fgCache.rangeBlocks(func(cacheKey, *cacheBlock) { fgCount++ })
	if fgCount != 0 {
		t.Fatalf("background reads inserted %d entries into foreground blockCache", fgCount)
	}

	// A different handle ID or run ID must not hit the cached extent.
	otherHandle := *rr
	otherHandle.src = &runs{s: rc, cache: fgCache, db: 8}
	readsBefore := rc.reads.Load()
	if b, err := otherHandle.pointBlock(at1, sc); err != nil || !bytes.Equal(b, good1) || rc.reads.Load() != readsBefore+1 {
		t.Fatalf("different handle hit stale cache: err=%v reads=%d want %d", err, rc.reads.Load(), readsBefore+1)
	}

	// Clearing bgBlockCache before snapshot release permanently disables reuse.
	sc.releaseBGEntry()
	bg.clear()
	if bg.bytes != 0 || bg.freeBytes != 0 || len(bg.entries) != 0 || !bg.released {
		t.Fatalf("cleared cache still holds state: bytes=%d free=%d entries=%d released=%v", bg.bytes, bg.freeBytes, len(bg.entries), bg.released)
	}
	if e, buf, admit := bg.lookupOrNote(bgBlockKey{db: rr.src.db, run: rr.meta.id, at: at1}, int64(len(good1))); e != nil || buf != nil || admit {
		t.Fatalf("lookupOrNote after clear = (%v, %v, %v), want nil/nil/false", e, buf, admit)
	}
	if e := bg.putPinned(bgBlockKey{db: rr.src.db, run: rr.meta.id, at: at1}, bytes.Clone(good1)); e != nil {
		t.Fatal("putPinned after clear returned non-nil entry")
	}
}

// TestBGBlockCacheSnapshotConcurrencyAndReopen exercises concurrent background
// readers under a tight budget, foreground cache preservation, cancellation,
// scattered reads, and full DB close/reopen isolation.
func TestBGBlockCacheSnapshotConcurrencyAndReopen(t *testing.T) {
	// Build a file-backed s4db database with multiple on-disk run data blocks.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "bg-reopen.s4wave")
	const totalKeys = 3000
	keys := make([][]byte, totalKeys)
	vals := make([][]byte, totalKeys)
	for i := range totalKeys {
		keys[i] = []byte("k/" + leftPadInt(i, 6))
		vals[i] = bytes.Repeat([]byte{byte(i)}, 200+(i%5)*120)
	}
	err := Build(ctx, path, Options{CacheBytes: 1 << 20}, func(yield func(k, v []byte) error) error {
		for i := range totalKeys {
			if err := yield(keys[i], vals[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	// Open with a tight 64 KiB background snapshot cache so evictions and buffer
	// recycling run heavily across concurrent workers.
	db, err := Open(path, Options{CacheBytes: 256 << 10, BackgroundSnapshotCacheBytes: 64 << 10})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Warm a small foreground key set in foreground blockCache.
	fgKeys := keys[:16]
	fgTx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatalf("fg tx: %v", err)
	}
	if _, _, err := fgTx.(*Tx).GetBatch(ctx, fgKeys); err != nil {
		fgTx.Discard()
		t.Fatalf("warm fg: %v", err)
	}
	fgTx.Discard()
	fgEntriesBefore := 0
	db.runs.cache.rangeBlocks(func(cacheKey, *cacheBlock) { fgEntriesBefore++ })

	// Run repeated concurrent background lookups inside one pinned snapshot and
	// check exact values, hard budget bounds, and race freedom.
	bgCtx := block.WithBackground(ctx)
	tx, err := db.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatalf("bg tx: %v", err)
	}
	stx := tx.(*Tx)
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for w := range 8 {
		wg.Go(func() {
			batch := make([][]byte, 64)
			for round := range 8 {
				for j := range batch {
					idx := (round*37 + j*13 + w*5) % totalKeys
					batch[j] = keys[idx]
				}
				got, found, gerr := stx.GetBatch(bgCtx, batch)
				if gerr != nil {
					errCh <- gerr
					return
				}
				for j := range batch {
					idx := (round*37 + j*13 + w*5) % totalKeys
					if !found[j] || !bytes.Equal(got[j], vals[idx]) {
						errCh <- errors.New("value mismatch in concurrent background GetBatch")
						return
					}
				}
			}
		})
	}
	wg.Wait()
	close(errCh)
	for gerr := range errCh {
		t.Fatal(gerr)
	}
	if stx.bgCache == nil || stx.bgCache.bytes+stx.bgCache.freeBytes > stx.bgCache.budget {
		t.Fatalf("bgCache exceeded hard budget: %+v", stx.bgCache)
	}

	// Discard must detach stx.bgCache while keeping DB-owned bgCache reusable
	// across background transactions, and preserve fg entries.
	captured := stx.bgCache
	tx.Discard()
	if stx.bgCache != nil || captured.released {
		t.Fatalf("Discard detached bgCache unexpectedly: ptr=%v released=%v", stx.bgCache, captured.released)
	}
	fgEntriesAfter := 0
	db.runs.cache.rangeBlocks(func(cacheKey, *cacheBlock) { fgEntriesAfter++ })
	if fgEntriesAfter < fgEntriesBefore {
		t.Fatalf("foreground cache shrank from %d to %d under background reads", fgEntriesBefore, fgEntriesAfter)
	}

	// Cancelled context stops Get and GetBatch cleanly and Discard clears bgCache.
	cancelCtx, cancel := context.WithCancel(bgCtx)
	txCancel, err := db.NewTransaction(cancelCtx, false)
	if err != nil {
		t.Fatalf("cancel tx: %v", err)
	}
	cancel()
	if _, _, err := txCancel.(*Tx).GetBatch(cancelCtx, keys[:8]); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled GetBatch err = %v, want context.Canceled", err)
	}
	txCancel.Discard()

	// Close must clear the DB-owned bgCache cleanly.
	oldDBID := db.runs.db
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !captured.released || captured.bytes != 0 || captured.freeBytes != 0 {
		t.Fatalf("Close did not clear bgCache cleanly: released=%v bytes=%d free=%d", captured.released, captured.bytes, captured.freeBytes)
	}

	// Reopen on a new handle ID and verify scattered 1-touch reads stay out of bgCache.
	dbScat, err := Open(path, Options{CacheBytes: 256 << 10, BackgroundSnapshotCacheBytes: 256 << 10})
	if err != nil {
		t.Fatalf("reopen scattered: %v", err)
	}
	txScat, err := dbScat.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatalf("scattered tx: %v", err)
	}

	// Read 20 scattered keys once each; second-touch admission must admit zero entries.
	scatKeys := make([][]byte, 20)
	for i := range scatKeys {
		scatKeys[i] = keys[(i*149)%totalKeys]
	}
	if _, _, err := txScat.(*Tx).GetBatch(bgCtx, scatKeys); err != nil {
		t.Fatalf("scattered GetBatch: %v", err)
	}
	if n := len(txScat.(*Tx).bgCache.entries); n != 0 {
		t.Fatalf("scattered 1-touch reads admitted %d entries, want 0", n)
	}
	txScat.Discard()
	if err := dbScat.Close(); err != nil {
		t.Fatalf("Close scattered: %v", err)
	}
	db2, err := Open(path, Options{CacheBytes: 256 << 10, BackgroundSnapshotCacheBytes: 256 << 10})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = db2.Close() }()
	if db2.runs.db == oldDBID {
		t.Fatalf("reopened handle kept same db cache ID %d", oldDBID)
	}
	tx2, err := db2.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatalf("reopen tx: %v", err)
	}
	got, found, err := tx2.(*Tx).GetBatch(bgCtx, keys[:32])
	tx2.Discard()
	if err != nil {
		t.Fatalf("reopen GetBatch: %v", err)
	}
	for i := range 32 {
		if !found[i] || !bytes.Equal(got[i], vals[i]) {
			t.Fatalf("reopen mismatch at %d", i)
		}
	}
}

// slicesConcat concatenates slices into one fresh byte slice.
func slicesConcat(parts ...[]byte) []byte {
	var total int
	for _, p := range parts {
		total += len(p)
	}
	out := make([]byte, 0, total)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// leftPadInt formats n zero-padded to width digits.
func leftPadInt(n, width int) string {
	s := strconv.Itoa(n)
	if len(s) >= width {
		return s
	}
	return string(bytes.Repeat([]byte("0"), width-len(s))) + s
}

// TestBGBlockCacheProcessStats verifies that ProcessBGReadStats tracks
// background cache misses, admissions, hits, evictions, and verified block
// reads accurately.
func TestBGBlockCacheProcessStats(t *testing.T) {
	// Capture baseline counters and construct a tight 32 KiB bgBlockCache.
	before := ProcessBGReadStats()
	c := newBGBlockCache(32 << 10)
	defer c.clear()

	// Touch k1 twice to admit via ghost, then hit k1 on the third touch.
	k1 := bgBlockKey{db: 1, run: 1, at: ref{off: 1, n: 8 << 10}}
	if e, _, admit := c.lookupOrNote(k1, 8<<10); e != nil || admit {
		t.Fatalf("touch 1 unexpected hit=%v admit=%v", e != nil, admit)
	}
	if e, _, admit := c.lookupOrNote(k1, 8<<10); e != nil || !admit {
		t.Fatalf("touch 2 expected admit, got hit=%v admit=%v", e != nil, admit)
	}
	e1 := c.putPinned(k1, make([]byte, 8<<10))
	if e1 == nil {
		t.Fatal("putPinned(k1) returned nil")
	}
	c.releaseEntry(e1)

	// Confirm touch 3 hits k1 and updates ProcessBGReadStats.
	eHit, _, _ := c.lookupOrNote(k1, 8<<10)
	if eHit == nil {
		t.Fatal("touch 3 expected bgCache hit")
	}
	c.releaseEntry(eHit)

	// Admit five more 8 KiB blocks to force at least one eviction.
	for i := uint64(2); i <= 6; i++ {
		ki := bgBlockKey{db: 1, run: 1, at: ref{off: i, n: 8 << 10}}
		_, _, _ = c.lookupOrNote(ki, 8<<10)
		_, _, _ = c.lookupOrNote(ki, 8<<10)
		if e := c.putPinned(ki, make([]byte, 8<<10)); e != nil {
			c.releaseEntry(e)
		}
	}

	// Verify misses, hits, admits, and evictions all advanced.
	after := ProcessBGReadStats()
	if after.BGCacheHits <= before.BGCacheHits {
		t.Fatalf("bgCacheHits did not advance: %d -> %d", before.BGCacheHits, after.BGCacheHits)
	}
	if after.BGCacheMisses <= before.BGCacheMisses {
		t.Fatalf("bgCacheMisses did not advance: %d -> %d", before.BGCacheMisses, after.BGCacheMisses)
	}
	if after.BGCacheAdmits <= before.BGCacheAdmits {
		t.Fatalf("bgCacheAdmits did not advance: %d -> %d", before.BGCacheAdmits, after.BGCacheAdmits)
	}
	if after.BGCacheEvictions <= before.BGCacheEvictions {
		t.Fatalf("bgCacheEvictions did not advance: %d -> %d", before.BGCacheEvictions, after.BGCacheEvictions)
	}
}

// TestBGBlockCacheCrossTxReuse verifies that the DB-owned bgBlockCache reuses
// verified immutable run blocks across separate background transactions while
// preserving MVCC snapshot isolation for concurrent writes and clearing cleanly
// on DB.Close.
func TestBGBlockCacheCrossTxReuse(t *testing.T) {
	// Build a small on-disk s4db file and reopen with a 2 MiB bgCache.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "bg-cross-tx.s4wave")
	const totalKeys = 1000
	keys := make([][]byte, totalKeys)
	vals := make([][]byte, totalKeys)
	for i := range totalKeys {
		keys[i] = []byte("k/" + leftPadInt(i, 6))
		vals[i] = bytes.Repeat([]byte{byte(i)}, 256)
	}
	err := Build(ctx, path, Options{CacheBytes: 1 << 20}, func(yield func(k, v []byte) error) error {
		for i := range totalKeys {
			if err := yield(keys[i], vals[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	db, err := Open(path, Options{CacheBytes: 64 << 10, BackgroundSnapshotCacheBytes: 2 << 20})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	bgCtx := block.WithBackground(ctx)
	target := keys[100:120]

	// Tx 1: first touch populates ghost filter.
	tx1, err := db.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tx1.(*Tx).GetBatch(bgCtx, target); err != nil {
		t.Fatal(err)
	}
	tx1.Discard()

	// Tx 2: second touch admits the immutable run blocks into db.bgCache.
	tx2, err := db.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tx2.(*Tx).GetBatch(bgCtx, target); err != nil {
		t.Fatal(err)
	}
	tx2.Discard()

	// Tx 3: third touch hits db.bgCache with zero new background block reads.
	before := ProcessBGReadStats()
	tx3, err := db.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := tx3.(*Tx).GetBatch(bgCtx, target)
	tx3.Discard()
	if err != nil {
		t.Fatal(err)
	}
	after := ProcessBGReadStats()
	for i := range target {
		if !found[i] || !bytes.Equal(got[i], vals[100+i]) {
			t.Fatalf("tx3 key %d mismatch", i)
		}
	}
	if after.BlockReads != before.BlockReads {
		t.Fatalf("tx3 performed %d block reads, want 0 (cross-tx bgCache hit)", after.BlockReads-before.BlockReads)
	}
	if after.BGCacheHits <= before.BGCacheHits {
		t.Fatalf("tx3 bgCacheHits did not increase: before=%d after=%d", before.BGCacheHits, after.BGCacheHits)
	}

	// Pin the old snapshot across a write. Both snapshots share a cache
	// but must see different versions of the same key.
	old, err := db.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Discard()

	// Overwrite the key and check the latest snapshot first.
	wtx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	updated := []byte("updated-value-v2")
	if err := wtx.Set(ctx, target[0], updated); err != nil {
		t.Fatal(err)
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	tx4, err := db.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatal(err)
	}
	got4, found4, err := tx4.(*Tx).GetBatch(bgCtx, target[:1])
	tx4.Discard()
	if err != nil || !found4[0] || !bytes.Equal(got4[0], updated) {
		t.Fatalf("tx4 got=(%q, %v, %v), want %q", got4[0], found4[0], err, updated)
	}

	// The earlier transaction must still see the original immutable bytes.
	prior, ok, err := old.Get(bgCtx, target[0])
	if err != nil || !ok || !bytes.Equal(prior, vals[100]) {
		t.Fatalf("pinned snapshot returned %q, found=%v err=%v", prior, ok, err)
	}
	old.Discard()

	// Closing the handle must release resident and recycled bytes.
	captured := db.bgCache
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if !captured.released || captured.bytes != 0 || captured.freeBytes != 0 {
		t.Fatalf("Close did not clear bgCache: released=%v bytes=%d free=%d", captured.released, captured.bytes, captured.freeBytes)
	}
}
