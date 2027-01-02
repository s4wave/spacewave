package kvtx_block_pagetree

import (
	"strconv"
	"testing"
)

// bufferRemovals stores n keys past the prefix "a/", and returns a write
// transaction that has removed all of them without a flush.
func bufferRemovals(tb testing.TB, n int) (*testTree, *Tx) {
	// Store the keys.
	tb.Helper()
	keys := make([][]byte, n)
	for i := range keys {
		keys[i] = strconv.AppendInt([]byte("b/"), int64(i), 10)
	}
	tt := newTestTree(tb)
	tt.set(keys, []byte("value"))

	// Remove them in one open transaction.
	tx := tt.write()
	for _, key := range keys {
		if err := tx.Delete(tb.Context(), key); err != nil {
			tb.Fatal(err)
		}
	}
	return tt, tx
}

// TestPrefixScanStopsAtRemovals checks that a scan of a prefix reads no page
// for the removed keys past its end.
func TestPrefixScanStopsAtRemovals(t *testing.T) {
	// Scan an empty prefix below the removed keys in both directions.
	tt, tx := bufferRemovals(t, 20000)
	defer tx.Discard()
	for _, reverse := range []bool{false, true} {
		tt.store.reset()
		it := tx.Iterate(t.Context(), []byte("a/"), true, reverse)
		if it.Next() {
			t.Fatalf("scan found %q", it.Key())
		}
		if err := it.Err(); err != nil {
			t.Fatal(err)
		}
		it.Close()

		// One descent reads a page per level.
		if gets := tt.store.gets.Load(); gets > 8 {
			t.Fatalf("scan (reverse=%v) past 20000 removals read %d blocks", reverse, gets)
		}
	}
}

// BenchmarkPrefixScanBesideRemovals scans an empty prefix below n buffered
// removals. The cost must not grow with n.
func BenchmarkPrefixScanBesideRemovals(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Buffer the removals, then scan below them.
			_, tx := bufferRemovals(b, n)
			defer tx.Discard()
			for b.Loop() {
				it := tx.Iterate(b.Context(), []byte("a/"), true, false)
				if it.Next() {
					b.Fatalf("scan found %q", it.Key())
				}
				it.Close()
			}
		})
	}
}
