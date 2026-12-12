package kvtx_block_okra

import (
	"bytes"
	"context"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block/blob"
)

func TestTxIteratorSeekPrefixAndValueCursor(t *testing.T) {
	// Publish values under matching and unrelated key prefixes.
	ctx := context.Background()
	store := newOkraTestStore()
	rootRef := writeMutatedOkraRoot(t, ctx, store, func(tx *Tx) {
		for _, key := range []string{"aa/0", "aa/1", "aa/2", "ab/0", "b/0"} {
			if err := tx.Set(ctx, []byte(key), []byte("value-"+key)); err != nil {
				t.Fatal(err)
			}
		}
	})

	// Open the published tree for iterator checks.
	readTx := openOkraRoot(t, ctx, store, rootRef, false)
	defer readTx.Discard()

	// Require forward prefix traversal to visit matching keys in order.
	forward := readTx.Iterate(ctx, []byte("aa/"), true, false)
	defer forward.Close()
	if err := forward.Seek(nil); err != nil {
		t.Fatal(err)
	}
	assertOkraIteratorKeys(t, forward, []string{"aa/0", "aa/1", "aa/2"})

	// Require reverse prefix traversal to visit matching keys in reverse order.
	reverse := readTx.Iterate(ctx, []byte("aa/"), true, true)
	defer reverse.Close()
	if err := reverse.Seek(nil); err != nil {
		t.Fatal(err)
	}
	assertOkraIteratorKeys(t, reverse, []string{"aa/2", "aa/1", "aa/0"})

	// Require forward seeking to begin at the next matching key.
	seekForward := readTx.Iterate(ctx, []byte("aa/"), true, false)
	defer seekForward.Close()
	if err := seekForward.Seek([]byte("aa/1.5")); err != nil {
		t.Fatal(err)
	}
	assertOkraIteratorKeys(t, seekForward, []string{"aa/2"})

	// Require reverse seeking to begin at the preceding matching key.
	seekReverse := readTx.Iterate(ctx, []byte("aa/"), true, true)
	defer seekReverse.Close()
	if err := seekReverse.Seek([]byte("aa/1.5")); err != nil {
		t.Fatal(err)
	}
	assertOkraIteratorKeys(t, seekReverse, []string{"aa/1", "aa/0"})

	// Require an absent prefix to produce an exhausted iterator without error.
	missing := readTx.Iterate(ctx, []byte("missing/"), true, false)
	defer missing.Close()
	if err := missing.Seek(nil); err != nil {
		t.Fatal(err)
	}
	if missing.Valid() {
		t.Fatalf("missing prefix iterator valid at %q", missing.Key())
	}
	if err := missing.Err(); err != nil {
		t.Fatal(err)
	}

	// Position a block iterator at the first matching value.
	blockIter := readTx.BlockIterate(ctx, []byte("aa/"), true, false)
	defer blockIter.Close()
	if err := blockIter.Seek(nil); err != nil {
		t.Fatal(err)
	}
	if !blockIter.Valid() {
		t.Fatal("expected valid block iterator")
	}

	// Fetch the matching value through the block iterator cursor.
	valueCursor := blockIter.ValueCursor()
	if valueCursor == nil {
		t.Fatal("missing value cursor")
	}
	value, err := blob.FetchToBytes(ctx, valueCursor)
	if err != nil {
		t.Fatal(err)
	}

	// Require the block iterator cursor to contain the first matching value.
	if !bytes.Equal(value, []byte("value-aa/0")) {
		t.Fatalf("value cursor = %q, want value-aa/0", value)
	}
}

func TestTxScanPrefix(t *testing.T) {
	// Publish values under matching and unrelated key prefixes.
	ctx := context.Background()
	store := newOkraTestStore()
	rootRef := writeMutatedOkraRoot(t, ctx, store, func(tx *Tx) {
		for _, key := range []string{"aa/0", "aa/1", "ab/0", "b/0"} {
			if err := tx.Set(ctx, []byte(key), []byte("value-"+key)); err != nil {
				t.Fatal(err)
			}
		}
	})

	// Open the published tree for prefix scans.
	readTx := openOkraRoot(t, ctx, store, rootRef, false)
	defer readTx.Discard()

	// Collect matching keys and values through the prefix scan callback.
	var keys []string
	err := readTx.ScanPrefix(ctx, []byte("aa/"), func(key, value []byte) error {
		keys = append(keys, string(key)+"="+string(value))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Require the prefix scan to return both matching key-value pairs.
	if want := []string{"aa/0=value-aa/0", "aa/1=value-aa/1"}; !equalStrings(keys, want) {
		t.Fatalf("ScanPrefix = %v, want %v", keys, want)
	}

	// Collect matching keys through the keys-only scan callback.
	keys = nil
	err = readTx.ScanPrefixKeys(ctx, []byte("aa/"), func(key []byte) error {
		keys = append(keys, string(key))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Require the keys-only scan to return both matching keys.
	if want := []string{"aa/0", "aa/1"}; !equalStrings(keys, want) {
		t.Fatalf("ScanPrefixKeys = %v, want %v", keys, want)
	}
}

func assertOkraIteratorKeys(t *testing.T, iter interface {
	Valid() bool
	Key() []byte
	Next() bool
	Err() error
}, expected []string,
) {
	// Compare each iterator position with the expected key sequence.
	t.Helper()
	for idx, exp := range expected {
		if idx != 0 && !iter.Next() {
			t.Fatalf("iterator stopped before %s", exp)
		}
		if !iter.Valid() {
			t.Fatalf("iterator invalid, expected key %s", exp)
		}
		if got := string(iter.Key()); got != exp {
			t.Fatalf("iterator key = %s, want %s", got, exp)
		}
	}

	// Require the iterator to remain exhausted after the expected keys.
	if iter.Next() || iter.Valid() {
		t.Fatalf("iterator still valid at %q", iter.Key())
	}
	if iter.Next() || iter.Valid() {
		t.Fatalf("iterator restarted after exhaustion at %q", iter.Key())
	}
	if err := iter.Err(); err != nil {
		t.Fatal(err)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for idx := range a {
		if a[idx] != b[idx] {
			return false
		}
	}
	return true
}

// formatSeqKey formats a zero-padded 4-digit test key under prefix.
func formatSeqKey(prefix string, i int) string {
	s := strconv.Itoa(i)
	for len(s) < 4 {
		s = "0" + s
	}
	return prefix + s
}

// TestIteratorRepeatedSeek verifies forward and reverse repeated seeks across
// same-leaf, adjacent-leaf, far-jump, out-of-bounds, and mutable-tree cases.
func TestIteratorRepeatedSeek(t *testing.T) {
	// Build a multi-page Okra tree of even-numbered keys.
	ctx := context.Background()
	store := newOkraTestStore()
	const count = 400
	rootRef := writeMutatedOkraRoot(t, ctx, store, func(tx *Tx) {
		for i := 0; i < count; i += 2 {
			k := formatSeqKey("k/", i)
			if err := tx.Set(ctx, []byte(k), []byte("v")); err != nil {
				t.Fatal(err)
			}
		}
	})

	// Open a read-only iterator and exercise forward seeks across leaf bounds.
	readTx := openOkraRoot(t, ctx, store, rootRef, false)
	defer readTx.Discard()
	fwd := readTx.Iterate(ctx, []byte("k/"), true, false)
	defer fwd.Close()
	for _, tc := range []struct {
		target string
		want   string
		valid  bool
	}{
		{formatSeqKey("k/", 0), formatSeqKey("k/", 0), true},
		{formatSeqKey("k/", 3), formatSeqKey("k/", 4), true},
		{formatSeqKey("k/", 4), formatSeqKey("k/", 4), true},
		{formatSeqKey("k/", 15), formatSeqKey("k/", 16), true},
		{formatSeqKey("k/", 60), formatSeqKey("k/", 60), true},
		{formatSeqKey("k/", 397), formatSeqKey("k/", 398), true},
		{formatSeqKey("k/", 399), "", false},
		{formatSeqKey("k/", 10), formatSeqKey("k/", 10), true},
		{formatSeqKey("k/", 12), formatSeqKey("k/", 12), true},
	} {
		if err := fwd.Seek([]byte(tc.target)); err != nil {
			t.Fatalf("forward Seek(%s): %v", tc.target, err)
		}
		if fwd.Valid() != tc.valid {
			t.Fatalf("forward Seek(%s) valid=%v, want %v", tc.target, fwd.Valid(), tc.valid)
		}
		if tc.valid && string(fwd.Key()) != tc.want {
			t.Fatalf("forward Seek(%s) key=%s, want %s", tc.target, fwd.Key(), tc.want)
		}
	}

	// Open a reverse read-only iterator and exercise reverse seeks across leaf bounds.
	rev := readTx.Iterate(ctx, []byte("k/"), true, true)
	defer rev.Close()
	for _, tc := range []struct {
		target string
		want   string
		valid  bool
	}{
		{formatSeqKey("k/", 399), formatSeqKey("k/", 398), true},
		{formatSeqKey("k/", 395), formatSeqKey("k/", 394), true},
		{formatSeqKey("k/", 350), formatSeqKey("k/", 350), true},
		{formatSeqKey("k/", 20), formatSeqKey("k/", 20), true},
		{formatSeqKey("k/", 1), formatSeqKey("k/", 0), true},
		{"a/0000", "", false},
		{formatSeqKey("k/", 200), formatSeqKey("k/", 200), true},
		{formatSeqKey("k/", 199), formatSeqKey("k/", 198), true},
	} {
		if err := rev.Seek([]byte(tc.target)); err != nil {
			t.Fatalf("reverse Seek(%s): %v", tc.target, err)
		}
		if rev.Valid() != tc.valid {
			t.Fatalf("reverse Seek(%s) valid=%v, want %v", tc.target, rev.Valid(), tc.valid)
		}
		if tc.valid && string(rev.Key()) != tc.want {
			t.Fatalf("reverse Seek(%s) key=%s, want %s", tc.target, rev.Key(), tc.want)
		}
	}

	// Verify that a mutable cursorWalk iterator sees writes committed between Seeks.
	writeTx := openOkraRoot(t, ctx, store, rootRef, true)
	defer writeTx.Discard()
	mutIt := writeTx.Iterate(ctx, []byte("k/"), true, false)
	defer mutIt.Close()
	if err := mutIt.Seek([]byte(formatSeqKey("k/", 1))); err != nil {
		t.Fatal(err)
	}
	if !mutIt.Valid() || string(mutIt.Key()) != formatSeqKey("k/", 2) {
		t.Fatalf("mutable Seek before write = %q (valid=%v), want k/0002", mutIt.Key(), mutIt.Valid())
	}
	if err := writeTx.Set(ctx, []byte(formatSeqKey("k/", 1)), []byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := writeTx.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := mutIt.Seek([]byte(formatSeqKey("k/", 1))); err != nil {
		t.Fatal(err)
	}
	if !mutIt.Valid() || string(mutIt.Key()) != formatSeqKey("k/", 1) {
		t.Fatalf("mutable Seek after write = %q (valid=%v), want k/0001", mutIt.Key(), mutIt.Valid())
	}
}

// BenchmarkIteratorRepeatedSeek measures repeated forward seeks across a
// multi-page read-only tree, matching nodegraph's pastInKeys scan pattern.
func BenchmarkIteratorRepeatedSeek(b *testing.B) {
	// Populate a multi-page tree with 1000 keys and prebuild seek targets.
	ctx := context.Background()
	store := newOkraTestStore()
	const count = 1000
	rootRef := writeMutatedOkraRoot(b, ctx, store, func(tx *Tx) {
		for i := range count {
			if err := tx.Set(ctx, []byte(formatSeqKey("k/", i)), []byte("v")); err != nil {
				b.Fatal(err)
			}
		}
	})
	targets := make([][]byte, 0, count/2)
	for i := 0; i < count; i += 2 {
		targets = append(targets, []byte(formatSeqKey("k/", i)))
	}
	readTx := openOkraRoot(b, ctx, store, rootRef, false)
	defer readTx.Discard()

	// Time repeated forward seeks across the full tree.
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		it := readTx.Iterate(ctx, []byte("k/"), true, false)
		for _, target := range targets {
			if err := it.Seek(target); err != nil {
				b.Fatal(err)
			}
		}
		it.Close()
	}
}
