package os_build_service

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	os_build "github.com/s4wave/spacewave/os/build"
)

// TestBrowseCacheClosedRejectsConcurrentStore verifies that closeBrowseCache
// prevents concurrent in-flight cache misses from inserting leaked mounts.
func TestBrowseCacheClosedRejectsConcurrentStore(t *testing.T) {
	s := &Service{
		browseCache: make(map[string]*cachedBrowseSpace),
		nowFn:       time.Now,
	}

	const workers = 16
	var released atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			rel := s.storeCachedBrowseSpace(
				"run-"+string(rune(97+idx)),
				"space-1",
				nil,
				nil,
				&os_build.RunSnapshot{Phase: os_build.PhaseSucceeded},
				func() { released.Add(1) },
			)
			rel()
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		s.closeBrowseCache()
	}()
	close(start)
	wg.Wait()

	// Ensure close has completed and every mount opened during the race was released.
	s.closeBrowseCache()
	s.mu.Lock()
	remaining := len(s.browseCache)
	closed := s.browseCacheClosed
	s.mu.Unlock()
	if !closed || remaining != 0 {
		t.Fatalf("browseCacheClosed=%v remaining=%d, want true and 0", closed, remaining)
	}
	if got := released.Load(); got != workers {
		t.Fatalf("released=%d, want %d (leaked mount)", got, workers)
	}
}

// TestIsDefinitivelyImmutableBrowseSnapshot verifies that snapshots synthesized
// as failed while graph audit or handoff remain incomplete are not cached.
func TestIsDefinitivelyImmutableBrowseSnapshot(t *testing.T) {
	succeeded := &os_build.RunSnapshot{Phase: os_build.PhaseSucceeded, OutputsVerified: true}
	failed := &os_build.RunSnapshot{Phase: os_build.PhaseFailed}
	running := &os_build.RunSnapshot{Phase: os_build.PhaseRunning}

	if !isDefinitivelyImmutableBrowseSnapshot(succeeded, &BuildRunRecord{
		RequiresGraphAudit: true, GraphAuditVerified: true,
		RequiresSystemSourcesHandoff: true, HandoffCompleted: true,
	}) {
		t.Fatal("expected fully verified terminal snapshot to be cacheable")
	}
	if isDefinitivelyImmutableBrowseSnapshot(failed, &BuildRunRecord{
		RequiresGraphAudit: true, GraphAuditVerified: false,
	}) {
		t.Fatal("expected incomplete graph audit snapshot not to be cached")
	}
	if isDefinitivelyImmutableBrowseSnapshot(failed, &BuildRunRecord{
		RequiresSystemSourcesHandoff: true, HandoffCompleted: false,
	}) {
		t.Fatal("expected incomplete handoff snapshot not to be cached")
	}
	if isDefinitivelyImmutableBrowseSnapshot(running, &BuildRunRecord{}) {
		t.Fatal("expected non-terminal snapshot not to be cached")
	}
	if isDefinitivelyImmutableBrowseSnapshot(succeeded, nil) {
		t.Fatal("expected snapshot without persisted record not to be cached")
	}
}

// TestCleanBrowsePathRejectsTraversal verifies that raw parent-directory
// segments are rejected before root normalization can hide them.
func TestCleanBrowsePathRejectsTraversal(t *testing.T) {
	for _, bad := range []string{"..", "../etc/passwd", "/../secret", "a/../../b", "a/../b", `a\b`} {
		if got, err := cleanBrowsePath(bad); err == nil {
			t.Fatalf("cleanBrowsePath(%q) = %q, nil; want error", bad, got)
		}
	}
	for _, tc := range []struct{ raw, want string }{
		{"", ""},
		{"/", ""},
		{".", ""},
		{"bzImage", "bzImage"},
		{"/dir/sub/file.txt", "dir/sub/file.txt"},
	} {
		got, err := cleanBrowsePath(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("cleanBrowsePath(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}
}
