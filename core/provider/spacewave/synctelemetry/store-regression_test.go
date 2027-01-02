package synctelemetry

import (
	"testing"

	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
)

// stubFetchStats is a distinct FetchStatsProvider instance for registration tests.
type stubFetchStats struct {
	// hits is returned as IndexCacheHits so callers can identify the active generation.
	hits uint64
	// cb records the latest stats-changed callback installed on this provider.
	cb func()
}

// SnapshotStats returns the stub counters.
func (s *stubFetchStats) SnapshotStats() packfile_store.PackfileStoreStats {
	return packfile_store.PackfileStoreStats{IndexCacheHits: s.hits}
}

// SetStatsChangedCallback records the callback installed by Store.
func (s *stubFetchStats) SetStatsChangedCallback(cb func()) {
	s.cb = cb
}

// funcFetchStats is a non-comparable FetchStatsProvider implementation.
type funcFetchStats func() packfile_store.PackfileStoreStats

// SnapshotStats invokes the function provider.
func (f funcFetchStats) SnapshotStats() packfile_store.PackfileStoreStats {
	return f()
}

// TestRegisterStoreStaleReleaseKeepsNewerStore verifies that releasing an older
// block-store registration does not remove a newer registration for the same ID.
func TestRegisterStoreStaleReleaseKeepsNewerStore(t *testing.T) {
	// Register generation 1, then replace it with generation 2 for the same store ID.
	var store Store
	relOld := store.RegisterStore("bstore-1", &stubFetchStats{hits: 1})
	relNew := store.RegisterStore("bstore-1", &stubFetchStats{hits: 2})
	defer relNew()

	// Releasing generation 1 must leave generation 2 registered and visible.
	relOld()
	snap := store.Snapshot()
	if snap.StoreCount != 1 {
		t.Fatalf("StoreCount = %d, want 1 after stale release", snap.StoreCount)
	}
	if snap.IndexCacheHits != 2 {
		t.Fatalf("IndexCacheHits = %d, want 2 from newer store", snap.IndexCacheHits)
	}
}

// TestRegisterStoreSamePointerAndNonComparable verifies that monotonic tokens
// distinguish repeated registrations of the same pointer without clearing its
// active callback and handle non-comparable FetchStatsProvider implementations.
func TestRegisterStoreSamePointerAndNonComparable(t *testing.T) {
	// Re-register the same pointer and verify releasing generation 1 keeps generation 2.
	var store Store
	shared := &stubFetchStats{hits: 7}
	rel1 := store.RegisterStore("bstore-same", shared)
	rel2 := store.RegisterStore("bstore-same", shared)

	rel1()
	if snap := store.Snapshot(); snap.StoreCount != 1 || snap.IndexCacheHits != 7 {
		t.Fatalf("after stale same-pointer release: count=%d hits=%d, want 1 and 7", snap.StoreCount, snap.IndexCacheHits)
	}
	if shared.cb == nil {
		t.Fatal("stale release cleared active callback on re-registered provider")
	}

	// Releasing generation 2 removes the store and clears the callback.
	rel2()
	if snap := store.Snapshot(); snap.StoreCount != 0 {
		t.Fatalf("StoreCount = %d, want 0 after active release", snap.StoreCount)
	}
	if shared.cb != nil {
		t.Fatal("active release left callback registered")
	}

	// Non-comparable FetchStatsProvider values must register and release without panicking.
	fn1 := funcFetchStats(func() packfile_store.PackfileStoreStats {
		return packfile_store.PackfileStoreStats{IndexCacheHits: 11}
	})
	fn2 := funcFetchStats(func() packfile_store.PackfileStoreStats {
		return packfile_store.PackfileStoreStats{IndexCacheHits: 22}
	})
	relFn1 := store.RegisterStore("bstore-fn", fn1)
	relFn2 := store.RegisterStore("bstore-fn", fn2)
	relFn1()
	if snap := store.Snapshot(); snap.StoreCount != 1 || snap.IndexCacheHits != 22 {
		t.Fatalf("non-comparable stale release: count=%d hits=%d, want 1 and 22", snap.StoreCount, snap.IndexCacheHits)
	}
	relFn2()
}
