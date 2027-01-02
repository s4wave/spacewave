package kvtx_txcache

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
	sinmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// newTestTXCache builds a TXCache over a store holding the given keys.
func newTestTXCache(t *testing.T, sortScan bool, keys ...string) *TXCache {
	// Open a write transaction for the cache test store.
	ctx := context.Background()
	store := sinmem.NewStore()
	wtx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	// Populate and commit the underlying keys for the cache test.
	for _, k := range keys {
		if err := wtx.Set(ctx, []byte(k), []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Open a read transaction for the cache and register its cleanup.
	rtx, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rtx.Discard)
	return NewTXCache(rtx, sortScan)
}

// TestScanPrefixFiltersPendingSets verifies ScanPrefix only returns pending
// sets under the prefix.
func TestScanPrefixFiltersPendingSets(t *testing.T) {
	ctx := context.Background()
	for _, sortScan := range []bool{true, false} {
		tc := newTestTXCache(t, sortScan, "a/0", "b/0")
		for _, k := range []string{"a", "a/1", "b/1", "c"} {
			if err := tc.Set(ctx, []byte(k), []byte("v")); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		err := tc.ScanPrefix(ctx, []byte("a/"), func(key, value []byte) error {
			got = append(got, string(key))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if want := []string{"a/0", "a/1"}; !slices.Equal(got, want) {
			t.Fatalf("sortScan=%v: got %v, want %v", sortScan, got, want)
		}
	}
}

// TestScanPrefixUnsortedReturnsCallbackError verifies a callback error on a
// pending set is returned.
func TestScanPrefixUnsortedReturnsCallbackError(t *testing.T) {
	// Buffer a prefix key in an unsorted transaction cache.
	ctx := context.Background()
	tc := newTestTXCache(t, false)
	if err := tc.Set(ctx, []byte("a/1"), []byte("v")); err != nil {
		t.Fatal(err)
	}

	// Stop the unsorted cache scan through its callback error.
	errStop := errors.New("stop")
	err := tc.ScanPrefix(ctx, []byte("a/"), func(key, value []byte) error {
		return errStop
	})

	// Verify the cache scan returns the callback error.
	if !errors.Is(err, errStop) {
		t.Fatalf("got %v, want %v", err, errStop)
	}
}

// TestDeleteCopiesKey verifies Delete does not retain the caller's key slice.
func TestDeleteCopiesKey(t *testing.T) {
	// Delete an underlying key using a caller-owned byte slice.
	ctx := context.Background()
	tc := newTestTXCache(t, true, "abc")
	key := []byte("abc")
	if err := tc.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}

	// Reuse the caller key slice and check the originally deleted key.
	copy(key, "xyz")
	exists, err := tc.Exists(ctx, []byte("abc"))
	if err != nil {
		t.Fatal(err)
	}

	// Verify the cache retains the deleted key after the caller reuses its slice.
	if exists {
		t.Fatal("deleted key abc still exists after caller reused its slice")
	}
}

// TestSizeCountsPendingChanges verifies Size counts overwrites and deletes of
// missing keys correctly.
func TestSizeCountsPendingChanges(t *testing.T) {
	// Create a cache over two existing transaction keys.
	ctx := context.Background()
	tc := newTestTXCache(t, true, "a", "b")

	// Buffer an overwrite and a new key for the size check.
	// overwrite, new key, delete existing, delete missing
	for _, k := range []string{"a", "c"} {
		if err := tc.Set(ctx, []byte(k), []byte("v2")); err != nil {
			t.Fatal(err)
		}
	}

	// Buffer deletes of an existing key and a missing key.
	for _, k := range []string{"b", "missing"} {
		if err := tc.Delete(ctx, []byte(k)); err != nil {
			t.Fatal(err)
		}
	}

	// Measure the transaction size after the pending changes.
	n, err := tc.Size(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Verify overwrites and missing deletes preserve the expected key count.
	if n != 2 {
		t.Fatalf("size = %d, want 2", n)
	}

	// Buffer a missing-key delete in an empty transaction cache.
	empty := newTestTXCache(t, true)
	if err := empty.Delete(ctx, []byte("missing")); err != nil {
		t.Fatal(err)
	}

	// Measure the empty transaction size after its pending delete.
	n, err = empty.Size(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Verify deleting a missing key leaves the empty transaction size at zero.
	if n != 0 {
		t.Fatalf("size = %d, want 0", n)
	}
}

// TestScanPrefixCallbackWrites checks that a scan's callback may delete the
// keys it is given, both stored and pending.
func TestScanPrefixCallbackWrites(t *testing.T) {
	for _, sortScan := range []bool{true, false} {
		// Hold one stored and one pending key.
		ctx := t.Context()
		tc := newTestTXCache(t, sortScan, "a/0")
		if err := tc.Set(ctx, []byte("a/1"), []byte("v")); err != nil {
			t.Fatal(err)
		}

		// Delete every key the scan delivers.
		done := make(chan error, 1)
		go func() {
			done <- tc.ScanPrefixKeys(ctx, []byte("a/"), func(key []byte) error {
				return tc.Delete(ctx, key)
			})
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("sortScan=%v: scan deadlocked on its callback's delete", sortScan)
		}

		// Nothing remains.
		if size, err := tc.Size(ctx); err != nil || size != 0 {
			t.Fatalf("sortScan=%v: %d keys remain, %v", sortScan, size, err)
		}
	}
}

// reusedKeyOps delivers the keys of its scans in one buffer, as a store may.
type reusedKeyOps struct {
	kvtx.TxOps
}

// ScanPrefix scans with one key buffer.
func (o *reusedKeyOps) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	var buf []byte
	return o.TxOps.ScanPrefix(ctx, prefix, func(key, value []byte) error {
		buf = append(buf[:0], key...)
		return cb(buf, value)
	})
}

// TestScanPrefixReplacedKeysOnce checks that a scan delivers each replaced key
// once when the underlying scan reuses its key buffer.
func TestScanPrefixReplacedKeysOnce(t *testing.T) {
	// Replace every stored key.
	ctx := t.Context()
	keys := []string{"a/0", "a/1", "a/2"}
	tc := newTestTXCache(t, false, keys...)
	tc.underlying = &reusedKeyOps{TxOps: tc.underlying}
	for _, key := range keys {
		if err := tc.Set(ctx, []byte(key), []byte("new")); err != nil {
			t.Fatal(err)
		}
	}

	// The scan delivers each key with its new value, once.
	var got []string
	err := tc.ScanPrefix(ctx, []byte("a/"), func(key, value []byte) error {
		got = append(got, string(key)+"="+string(value))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if want := []string{"a/0=new", "a/1=new", "a/2=new"}; !slices.Equal(got, want) {
		t.Fatalf("scan delivered %q, want %q", got, want)
	}
}

// keysOnlyOps fails a scan that loads values.
type keysOnlyOps struct {
	kvtx.TxOps
}

// ScanPrefix refuses to load values.
func (o *keysOnlyOps) ScanPrefix(context.Context, []byte, func(key, value []byte) error) error {
	return errors.New("key scan loaded values")
}

// TestScanPrefixKeysLoadsNoValues checks that a key scan does not load the
// underlying values.
func TestScanPrefixKeysLoadsNoValues(t *testing.T) {
	for _, sortScan := range []bool{true, false} {
		tc := newTestTXCache(t, sortScan, "a/0", "a/1")
		tc.underlying = &keysOnlyOps{TxOps: tc.underlying}
		n := 0
		err := tc.ScanPrefixKeys(t.Context(), []byte("a/"), func([]byte) error {
			n++
			return nil
		})
		if err != nil || n != 2 {
			t.Fatalf("sortScan=%v: key scan delivered %d keys, %v", sortScan, n, err)
		}
	}
}
