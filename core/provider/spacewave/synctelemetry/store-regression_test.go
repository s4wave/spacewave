package synctelemetry

import (
	"testing"

	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
)

// stubFetchStats is a distinct FetchStatsProvider instance for registration tests.
type stubFetchStats struct {
	// hits is returned as IndexCacheHits so callers can identify the active generation.
	hits uint64
}

// SnapshotStats returns the stub counters.
func (s *stubFetchStats) SnapshotStats() packfile_store.PackfileStoreStats {
	return packfile_store.PackfileStoreStats{IndexCacheHits: s.hits}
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
