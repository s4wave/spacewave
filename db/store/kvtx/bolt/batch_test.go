//go:build !js && !wasip1

package store_kvtx_bolt

import (
	"context"
	"os"
	"path"
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
)

// newBatchTestStore opens a bolt store with a batch wrapper for tests.
func newBatchTestStore(t testing.TB, batchSize int) *BatchStore {
	// Allocate a temporary directory for the batched Bolt test store.
	t.Helper()
	dir, err := os.MkdirTemp("", "hydra-test-batch-")
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	// Open the Bolt test store and register its database cleanup.
	db, err := Open(path.Join(dir, "database.boltdb"), 0o644, nil, []byte("test-bucket"))
	if err != nil {
		t.Fatal(err.Error())
	}
	b := NewBatchStore(db, batchSize)
	t.Cleanup(func() {
		// End the shared write transaction, which Close would wait for.
		_ = b.Flush()
		_ = db.db.Close()
	})
	return b
}

// TestBatchStoreAbandonedTxDoesNotWedgeStore tests that abandoning a
// batched write transaction without Commit or Discard does not block the
// store: a later transaction must open and flush normally.
func TestBatchStoreAbandonedTxDoesNotWedgeStore(t *testing.T) {
	// Start a BatchStore for the abandoned transaction test.
	ctx := context.Background()
	b := newBatchTestStore(t, 4)

	// Abandon one transaction entirely.
	tx, err := b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	if err := tx.Set(ctx, []byte("lost"), []byte("value")); err != nil {
		t.Fatal(err.Error())
	}
	// No Commit, no Discard.

	// The store must remain usable.
	tx2, err := b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("store wedged after abandoned tx: %v", err)
	}
	if err := tx2.Set(ctx, []byte("kept"), []byte("value")); err != nil {
		t.Fatal(err.Error())
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}
	if err := b.Flush(); err != nil {
		t.Fatal(err.Error())
	}

	// Verify a later committed key remains readable after an abandoned transaction.
	rtx, err := b.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	val, found, err := rtx.Get(ctx, []byte("kept"))
	if err != nil || !found || string(val) != "value" {
		t.Fatalf("expected kept=value, found=%v err=%v", found, err)
	}
	rtx.Discard()
}

// TestBatchStoreDiscardDoesNotEraseCommittedWrites tests that discarding a
// virtual transaction before a flush leaves other committed transactions'
// writes intact.
func TestBatchStoreDiscardDoesNotEraseCommittedWrites(t *testing.T) {
	// Start a BatchStore for the discarded transaction test.
	ctx := context.Background()
	b := newBatchTestStore(t, 8)

	// Commit a buffered key before discarding another transaction.
	tx1, err := b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	if err := tx1.Set(ctx, []byte("one"), []byte("1")); err != nil {
		t.Fatal(err.Error())
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}

	// Discard a buffered insertion without changing the committed batch.
	tx3, err := b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	if err := tx3.Set(ctx, []byte("three"), []byte("3")); err != nil {
		t.Fatal(err.Error())
	}
	tx3.Discard()

	// Flush and verify both committed keys survive and the discarded key
	// is absent.
	if err := b.Flush(); err != nil {
		t.Fatal(err.Error())
	}
	rtx, err := b.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	for key, want := range map[string]string{"one": "1"} {
		val, found, err := rtx.Get(ctx, []byte(key))
		if err != nil || !found || string(val) != want {
			t.Fatalf("expected %s=%s after discard+flush, found=%v val=%q err=%v", key, want, found, val, err)
		}
	}
	_, found3, err := rtx.Get(ctx, []byte("three"))
	if err != nil {
		t.Fatal(err.Error())
	}
	if found3 {
		t.Fatal("discarded key three should not exist")
	}
	rtx.Discard()
}

// TestBatchStoreReadYourWrites tests that a transaction observes its own
// buffered writes before commit.
func TestBatchStoreReadYourWrites(t *testing.T) {
	// Start a BatchStore for buffered read and iteration checks.
	ctx := context.Background()
	b := newBatchTestStore(t, 8)

	// Buffer a key insertion and deletion within one write transaction.
	tx, err := b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	if err := tx.Set(ctx, []byte("a"), []byte("1")); err != nil {
		t.Fatal(err.Error())
	}
	if err := tx.Delete(ctx, []byte("gone")); err != nil {
		t.Fatal(err.Error())
	}

	// Verify the transaction reads its buffered insertion and deletion.
	val, found, err := tx.Get(ctx, []byte("a"))
	if err != nil || !found || string(val) != "1" {
		t.Fatalf("read-your-writes failed for a: found=%v val=%q err=%v", found, val, err)
	}
	_, found, err = tx.Get(ctx, []byte("gone"))
	if err != nil || found {
		t.Fatalf("expected deleted key to be invisible, found=%v err=%v", found, err)
	}

	// Iterate sees the merged view.
	var seen []string
	it := tx.Iterate(ctx, nil, true, false)
	for it.Next() {
		seen = append(seen, string(it.Key()))
	}
	if len(seen) != 1 || seen[0] != "a" {
		t.Fatalf("unexpected iteration view: %v", seen)
	}

	// Commit the transaction after checking its buffered view.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}
}

// TestBatchStoreSizeMergesBufferedWrites tests that Size counts buffered
// insertions of new keys and deletions of stored keys only.
func TestBatchStoreSizeMergesBufferedWrites(t *testing.T) {
	// Start a BatchStore and define a helper that checks the merged size.
	ctx := context.Background()
	b := newBatchTestStore(t, 8)
	checkSize := func(tx kvtx.Tx, want uint64) {
		t.Helper()
		size, err := tx.Size(ctx)
		if err != nil {
			t.Fatal(err.Error())
		}
		if size != want {
			t.Fatalf("size = %d, want %d", size, want)
		}
	}

	// Count one insertion but not the deletion of a missing key before the
	// store holds a bucket.
	tx, err := b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	if err := tx.Set(ctx, []byte("a"), []byte("1")); err != nil {
		t.Fatal(err.Error())
	}
	if err := tx.Delete(ctx, []byte("missing")); err != nil {
		t.Fatal(err.Error())
	}
	checkSize(tx, 1)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}

	// Replace the stored key with a new one and overwrite it twice.
	tx, err = b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tx.Discard()
	if err := tx.Delete(ctx, []byte("a")); err != nil {
		t.Fatal(err.Error())
	}
	for _, v := range []string{"2", "3"} {
		if err := tx.Set(ctx, []byte("b"), []byte(v)); err != nil {
			t.Fatal(err.Error())
		}
	}
	if err := tx.Delete(ctx, []byte("missing")); err != nil {
		t.Fatal(err.Error())
	}
	checkSize(tx, 1)
}

// commitBatch commits one BatchStore transaction holding the writes of fn.
func commitBatch(tb testing.TB, b *BatchStore, fn func(tx kvtx.Tx) error) {
	tb.Helper()
	tx, err := b.NewTransaction(tb.Context(), true)
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Discard()
	if err := fn(tx); err != nil {
		tb.Fatal(err)
	}
	if err := tx.Commit(tb.Context()); err != nil {
		tb.Fatal(err)
	}
}

// TestBatchStoreReadsAfterFlush checks that an open write transaction still
// reads the stored keys once a flush ends the batch's Bolt transaction. A key
// reported absent would let a read-modify-write replace its stored value.
func TestBatchStoreReadsAfterFlush(t *testing.T) {
	// Store a key, then flush the batch below an open transaction.
	ctx := t.Context()
	b := newBatchTestStore(t, 8)
	commitBatch(t, b, func(tx kvtx.Tx) error { return tx.Set(ctx, []byte("a/1"), []byte("one")) })
	tx, err := b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := b.Flush(); err != nil {
		t.Fatal(err)
	}

	// Every read finds the flushed key.
	value, found, err := tx.Get(ctx, []byte("a/1"))
	if err != nil || !found || string(value) != "one" {
		t.Fatalf("Get after a flush = %q, %v, %v", value, found, err)
	}
	if size, err := tx.Size(ctx); err != nil || size != 1 {
		t.Fatalf("Size after a flush = %d, %v", size, err)
	}
	var keys []string
	err = tx.ScanPrefixKeys(ctx, []byte("a/"), func(key []byte) error {
		keys = append(keys, string(key))
		return nil
	})
	if err != nil || !slices.Equal(keys, []string{"a/1"}) {
		t.Fatalf("scan after a flush = %q, %v", keys, err)
	}
}

// TestBatchStoreKeepsNilValue checks that a key set to a nil value is stored
// with an empty value, as the other stores keep it, and not deleted.
func TestBatchStoreKeepsNilValue(t *testing.T) {
	// Replace a stored value with nil and read it back in the transaction.
	ctx := t.Context()
	b := newBatchTestStore(t, 8)
	commitBatch(t, b, func(tx kvtx.Tx) error { return tx.Set(ctx, []byte("mark"), []byte("x")) })
	commitBatch(t, b, func(tx kvtx.Tx) error {
		if err := tx.Set(ctx, []byte("mark"), nil); err != nil {
			return err
		}
		if found, err := tx.Exists(ctx, []byte("mark")); err != nil || !found {
			t.Fatalf("Exists in the transaction = %v, %v", found, err)
		}
		return nil
	})

	// A later transaction finds the key with an empty value.
	rtx, err := b.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	value, found, err := rtx.Get(ctx, []byte("mark"))
	if err != nil || !found || len(value) != 0 {
		t.Fatalf("Get after the commit = %q, %v, %v", value, found, err)
	}
}

// TestBatchStoreCommitAfterDiscard checks that a commit of a discarded
// transaction fails, so its caller does not take the dropped writes as stored.
func TestBatchStoreCommitAfterDiscard(t *testing.T) {
	// Discard a transaction that holds a write.
	ctx := t.Context()
	tx, err := newBatchTestStore(t, 8).NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, []byte("lost"), []byte("x")); err != nil {
		t.Fatal(err)
	}
	tx.Discard()

	// Its commit and its later writes report that they were dropped.
	if err := tx.Commit(ctx); err != kvtx.ErrDiscarded {
		t.Fatalf("Commit after Discard = %v", err)
	}
	if err := tx.Set(ctx, []byte("lost"), []byte("x")); err != kvtx.ErrDiscarded {
		t.Fatalf("Set after Discard = %v", err)
	}
}

// TestBatchStoreReverseSeek checks that a reverse iterator seeks the greatest
// key at or below the target, begins at the last key, and is past the end
// below the first key.
func TestBatchStoreReverseSeek(t *testing.T) {
	// Merge stored and buffered keys into one reverse iterator.
	ctx := t.Context()
	b := newBatchTestStore(t, 8)
	commitBatch(t, b, func(tx kvtx.Tx) error {
		if err := tx.Set(ctx, []byte("b"), nil); err != nil {
			return err
		}
		return tx.Set(ctx, []byte("d"), nil)
	})
	tx, err := b.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := tx.Set(ctx, []byte("c"), nil); err != nil {
		t.Fatal(err)
	}
	it := tx.Iterate(ctx, nil, true, true)
	defer it.Close()

	// Seek each position and read the key it stands on.
	for _, seek := range []struct{ target, want string }{
		{target: "", want: "d"},
		{target: "cc", want: "c"},
		{target: "b", want: "b"},
		{target: "a", want: ""},
	} {
		if err := it.Seek([]byte(seek.target)); err != nil {
			t.Fatal(err)
		}
		if got := string(it.Key()); got != seek.want {
			t.Fatalf("reverse seek of %q stands on %q, want %q", seek.target, got, seek.want)
		}
	}
}

// TestTxSetCopiesValue checks that a caller may reuse its value buffer after
// Set. Bolt keeps the slice it is given until the commit.
func TestTxSetCopiesValue(t *testing.T) {
	// Set two keys from one buffer.
	ctx := t.Context()
	store := newBatchTestStore(t, 1).store
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	buf := []byte("one")
	if err := tx.Set(ctx, []byte("1"), buf); err != nil {
		t.Fatal(err)
	}
	copy(buf, "two")
	if err := tx.Set(ctx, []byte("2"), buf); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Each key holds the bytes its Set was given.
	rtx, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	for key, want := range map[string]string{"1": "one", "2": "two"} {
		if value, _, err := rtx.Get(ctx, []byte(key)); err != nil || string(value) != want {
			t.Fatalf("key %s holds %q, %v, want %q", key, value, err, want)
		}
	}
}

// BenchmarkBatchTxReadYourWrites reads back each of n buffered writes. The
// cost per read must not grow with n.
func BenchmarkBatchTxReadYourWrites(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Buffer n writes in one transaction.
			ctx := b.Context()
			tx, err := newBatchTestStore(b, 8).NewTransaction(ctx, true)
			if err != nil {
				b.Fatal(err)
			}
			defer tx.Discard()
			for i := range n {
				if err := tx.Set(ctx, strconv.AppendInt(nil, int64(i), 10), []byte("value")); err != nil {
					b.Fatal(err)
				}
			}

			// Read the keys in turn.
			for i := 0; b.Loop(); i++ {
				if _, found, err := tx.Get(ctx, strconv.AppendInt(nil, int64(i%n), 10)); err != nil || !found {
					b.Fatal(found, err)
				}
			}
		})
	}
}

// BenchmarkBatchTxScanPrefix scans a ten-key prefix beside n keys outside it.
// The cost must not grow with n.
func BenchmarkBatchTxScanPrefix(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Store ten keys in the prefix and n beside it.
			ctx := b.Context()
			store := newBatchTestStore(b, 8)
			commitBatch(b, store, func(tx kvtx.Tx) error {
				for i := range n + 10 {
					prefix := "other/"
					if i < 10 {
						prefix = "scan/"
					}
					if err := tx.Set(ctx, strconv.AppendInt([]byte(prefix), int64(i), 10), []byte("value")); err != nil {
						return err
					}
				}
				return nil
			})
			tx, err := store.NewTransaction(ctx, true)
			if err != nil {
				b.Fatal(err)
			}
			defer tx.Discard()

			// Scan the prefix.
			for b.Loop() {
				found := 0
				err := tx.ScanPrefix(ctx, []byte("scan/"), func(_, _ []byte) error {
					found++
					return nil
				})
				if err != nil || found != 10 {
					b.Fatal(found, err)
				}
			}
		})
	}
}
