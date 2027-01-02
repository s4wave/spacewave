package bldr_frontend

import (
	"sync"
	"testing"
	"time"
)

func TestReloadReporterStaleTimerDoesNotFlushNewerBatch(t *testing.T) {
	t.Parallel()

	// Fire a first batch whose timer races with a replacement batch for the same key.
	var mu sync.Mutex
	var emitted []*ReloadEvent
	rep := NewReloadReporter(nil)
	rep.mergeWindow = 15 * time.Millisecond
	rep.onEmit = func(event *ReloadEvent, _ int, _ string) {
		mu.Lock()
		emitted = append(emitted, event)
		mu.Unlock()
	}
	defer rep.Close()

	// Hold r.mu while the first batch's timer fires and blocks on r.mu, replace
	// the map entry with a fresh long-window batch under the same key, then
	// unlock so the stale timer callback runs deterministically against it.
	rep.Report(&ReloadEvent{SessionId: "sess-1", Sequence: 7, SavedFile: "old.ts"}, 2)
	rep.mu.Lock()
	time.Sleep(35 * time.Millisecond)
	rep.pending[reloadMergeKey{sessionID: "sess-1", sequence: 7}] = &pendingReloadBatch{
		event:    &ReloadEvent{SessionId: "sess-1", Sequence: 7, SavedFile: "new.ts"},
		pages:    1,
		expected: 2,
		timer:    time.AfterFunc(time.Hour, func() {}),
	}
	rep.mu.Unlock()

	time.Sleep(25 * time.Millisecond)
	mu.Lock()
	count := len(emitted)
	mu.Unlock()
	if count != 0 {
		t.Fatalf("stale timer prematurely evicted replacement batch and emitted %d events, want 0", count)
	}
}
