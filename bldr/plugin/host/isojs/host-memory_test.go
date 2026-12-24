//go:build !goscript

package plugin_host_isojs_test

import (
	"context"
	"runtime"
	"testing"
	"time"

	starpc_mock "github.com/aperturerobotics/starpc/mock"
	"github.com/aperturerobotics/starpc/srpc"
)

// TestPluginHostIsojsMemoryFlat checks that completed RPCs leave nothing behind
// in the plugin's VM: the process heap stays flat between early and late calls.
func TestPluginHostIsojsMemoryFlat(t *testing.T) {
	// Measure the collected heap when the plugin reaches each call count. The
	// plugin waits for its response meanwhile, so its VM is idle.
	const early, late = 2000, 6000
	calls := 0
	var earlyHeap, lateHeap uint64
	reached := make(chan struct{})
	liveHeap := func() uint64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	mux := srpc.NewMux()
	server := &starpc_mock.MockServer{
		MockRequestCb: func(_ context.Context, msg *starpc_mock.MockMsg) (*starpc_mock.MockMsg, error) {
			switch calls++; calls {
			case early:
				earlyHeap = liveHeap()
			case late:
				lateHeap = liveHeap()
				close(reached)
			}
			return msg, nil
		},
	}
	if err := server.Register(mux); err != nil {
		t.Fatal(err)
	}

	// Stop the plugin once it made the late call.
	script := bundleFixture(t, "host-memory_test.ts", nil)
	run := runHostPluginMux(t, script, mux, reached, time.Millisecond, 45*time.Second)
	if lateHeap == 0 {
		t.Fatalf("plugin made %d of %d calls: %v", calls, late, run.err)
	}

	// Allow for the calls' timeout timers, which pend for a while, and for the
	// garbage of one VM collection gap. Keeping each call's AbortController
	// alone would add 130 MB.
	t.Logf("heap after %d calls: %d bytes; after %d: %d bytes", early, earlyHeap, late, lateHeap)
	if lateHeap > earlyHeap+(64<<20) {
		t.Errorf("heap grew from %d to %d bytes across %d RPCs", earlyHeap, lateHeap, late-early)
	}
}
