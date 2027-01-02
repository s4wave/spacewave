//go:build !js && !wasip1

package common_test

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
	"github.com/s4wave/spacewave/db/store/kvtx/sqlite/common"
)

// openScanStore opens a store holding n keys of each prefix with values of
// size bytes.
func openScanStore(tb testing.TB, prefixes []string, n, size int) kvtx.Store {
	// Open a store on a temporary file.
	tb.Helper()
	ctx := tb.Context()
	db, err := store_kvtx_sqlite.Open(ctx, filepath.Join(tb.TempDir(), "scan.db"), "kv")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = db.Close() })

	// Store the keys in one transaction.
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Discard()
	for _, prefix := range prefixes {
		for i := range n {
			if err := tx.Set(ctx, strconv.AppendInt([]byte(prefix), int64(i), 10), make([]byte, size)); err != nil {
				tb.Fatal(err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		tb.Fatal(err)
	}
	return db
}

// scanKeys returns the keys a new read transaction scans with prefix.
func scanKeys(tb testing.TB, db kvtx.Store, prefix string) []string {
	// Open a read transaction for the scan.
	tb.Helper()
	ctx := tb.Context()
	tx, err := db.NewTransaction(ctx, false)
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Discard()

	// Collect the scanned keys.
	var keys []string
	err = tx.ScanPrefixKeys(ctx, []byte(prefix), func(key []byte) error {
		keys = append(keys, string(key))
		return nil
	})
	if err != nil {
		tb.Fatal(err)
	}
	return keys
}

// TestScanPrefixKeysBounds checks the keys of an empty prefix, a prefix with a
// successor and one without.
func TestScanPrefixKeysBounds(t *testing.T) {
	db := openScanStore(t, []string{"a/", "b/", "\xff\xff"}, 2, 1)
	for prefix, want := range map[string][]string{
		"":         {"a/0", "a/1", "b/0", "b/1", "\xff\xff0", "\xff\xff1"},
		"a/":       {"a/0", "a/1"},
		"\xff\xff": {"\xff\xff0", "\xff\xff1"},
		"c":        nil,
	} {
		if keys := scanKeys(t, db, prefix); !slices.Equal(keys, want) {
			t.Errorf("prefix %q holds %q, want %q", prefix, keys, want)
		}
	}
}

// TestScanPrefixKeysLoadsNoValues checks that a key scan allocates far less
// than the values it passes.
func TestScanPrefixKeysLoadsNoValues(t *testing.T) {
	// Store 64 values of 64 KiB.
	const n, size = 64, 64 << 10
	db := openScanStore(t, []string{"k/"}, n, size)

	// A scan of the keys allocates less than a tenth of the values.
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			scanKeys(b, db, "k/")
		}
	})
	if got := result.AllocedBytesPerOp(); got > n*size/10 {
		t.Fatalf("scan of %d keys allocated %d bytes beside %d bytes of values", n, got, n*size)
	}
}

// BenchmarkScanPrefixKeys scans 100 keys whose values hold n bytes. The cost
// must not grow with n.
func BenchmarkScanPrefixKeys(b *testing.B) {
	for _, n := range []int{10000, 100000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			db := openScanStore(b, []string{"k/"}, 100, n)
			b.ReportAllocs()
			for b.Loop() {
				scanKeys(b, db, "k/")
			}
		})
	}
}

// TestConnKeepCloseDuringPut checks that a connection put back while its keep
// closes returns to the pool, where the pool's close finds it.
func TestConnKeepCloseDuringPut(t *testing.T) {
	// Open a pool whose connections in use the test can count.
	db, err := store_kvtx_sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "keep.db"), "kv")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pool := db.GetDB()
	used := pool.Stats().InUse

	// Close a keep beside the put of its one connection, many times over.
	for i := range 2000 {
		keep := common.NewConnKeep(pool, 1)
		taken, closed := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(closed)
			<-taken
			keep.Close()
		}()
		if err := keep.Cycle(context.Background(), func() { close(taken) }); err != nil {
			t.Fatal(err)
		}
		<-closed
		if got := pool.Stats().InUse; got > used {
			t.Fatalf("close %d left %d connections out of the pool", i, got-used)
		}
	}
}
