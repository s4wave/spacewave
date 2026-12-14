package git_remote

import (
	"context"
	"os"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

// measurePushHeapCap stops a measured push whose heap passes 3 GiB.
const measurePushHeapCap = 3 << 30

// TestHelperPushMeasurement pushes master from an opt-in local repository into
// an empty World and reports the push time and peak heap. A push whose heap
// passes measurePushHeapCap is canceled after its heap profile is written to
// SPACEWAVE_PUSH_MEASURE_PROFILE, when set.
func TestHelperPushMeasurement(t *testing.T) {
	// Require an explicitly supplied fixture so ordinary checks stay small.
	source := os.Getenv("SPACEWAVE_PUSH_MEASURE_SOURCE")
	if source == "" {
		t.Skip("set SPACEWAVE_PUSH_MEASURE_SOURCE to a disposable repository's Git directory")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := NewHelper(newTestWorld(t, ctx), testRepoKey, source)

	// Sample the heap until the push ends, stopping it past the cap.
	var peak uint64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			peak = max(peak, ms.HeapInuse)
			if ms.HeapInuse > measurePushHeapCap {
				writeHeapProfile(t, os.Getenv("SPACEWAVE_PUSH_MEASURE_PROFILE"))
				cancel()
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()

	// Push master and report the measurement.
	start := time.Now()
	got := run(t, ctx, h, "push refs/heads/master:refs/heads/master\n\n")
	elapsed := time.Since(start)
	cancel()
	<-done
	t.Logf("push: %s; peak heap in use: %d MiB", elapsed, peak>>20)
	if strings.Count(got, "ok ") != 1 {
		t.Fatalf("push = %q", got)
	}
}

// writeHeapProfile writes the current heap profile to path, if set.
func writeHeapProfile(t *testing.T, path string) {
	// Skip the profile when no destination was supplied.
	if path == "" {
		return
	}

	// Write the profile, reporting failures without stopping the test.
	f, err := os.Create(path)
	if err != nil {
		t.Log(err)
		return
	}
	defer f.Close()
	if err := pprof.Lookup("heap").WriteTo(f, 0); err != nil {
		t.Log(err)
	}
}
