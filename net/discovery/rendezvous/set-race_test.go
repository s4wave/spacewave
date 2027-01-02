package rendezvous

import (
	"encoding/binary"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestRefreshKeepsConcurrentRebuild checks that a Refresh never brings back a
// Space that a concurrent Rebuild removed.
func TestRefreshKeepsConcurrentRebuild(t *testing.T) {
	// Give each Space its own source key.
	entries := make([]Entry, 200)
	for i := range entries {
		key := make([]byte, 32)
		binary.LittleEndian.PutUint64(key, uint64(i))
		entries[i] = Entry{Scope: ScopeSpace, ID: strconv.Itoa(i), Key: key}
	}

	// Race the refresh of a full table against a rebuild that empties it.
	now := time.Unix(int64(EpochDur/time.Second)*100, 0)
	for attempt := range 200 {
		s := NewSet()
		s.Rebuild(now, entries)
		var wg sync.WaitGroup
		wg.Go(func() { s.Refresh(now.Add(EpochDur)) })
		wg.Go(func() {
			time.Sleep(time.Duration(attempt) * 10 * time.Microsecond)
			s.Rebuild(now.Add(EpochDur), nil)
		})
		wg.Wait()
		if n := len(s.Advertise(nil, now.Add(EpochDur))); n != 0 {
			t.Fatalf("attempt %d: %d removed Spaces are advertised again", attempt, n)
		}
	}
}
