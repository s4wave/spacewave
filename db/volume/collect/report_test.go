package volume_collect

import (
	"testing"
	"time"

	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// TestStallReport checks that passes with work but no flip, settle or named
// hold report once an interval, and that an idle Volume never does.
func TestStallReport(t *testing.T) {
	// Each step is one pass a minute after the last.
	busy := block_gc.CollectResult{More: true, Generation: block_gc.Generation_GENERATION_OPEN}
	netted := block_gc.CollectResult{Netted: 1, Generation: block_gc.Generation_GENERATION_OPEN}
	idle := block_gc.CollectResult{Generation: block_gc.Generation_GENERATION_OPEN}
	settled := block_gc.CollectResult{Netted: 1, Generation: block_gc.Generation_GENERATION_SETTLED}
	settledBusy := block_gc.CollectResult{More: true, Generation: block_gc.Generation_GENERATION_SETTLED}
	for name, tc := range map[string]struct {
		pass  block_gc.CollectResult
		reset block_gc.CollectResult
		want  int
	}{
		"backlog":         {pass: busy, reset: busy, want: 2},
		"netting only":    {pass: netted, reset: netted, want: 2},
		"idle":            {pass: idle, reset: idle, want: 0},
		"settled":         {pass: settled, reset: settled, want: 0},
		"settled backlog": {pass: settledBusy, reset: settledBusy, want: 2},
		"flip resets":     {pass: busy, reset: block_gc.CollectResult{Flipped: true}, want: 1},
		"settle resets":   {pass: busy, reset: block_gc.CollectResult{Settled: true}, want: 1},
		"hold resets":     {pass: busy, reset: block_gc.CollectResult{FlipHold: block_gc.FlipHoldFront}, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			// Run eleven passes with the reset at minute four, so only an
			// unbroken stall reaches two intervals.
			var r stallReport
			var got int
			start := time.Unix(1000, 0)
			for i := range 11 {
				res := tc.pass
				if i == 4 {
					res = tc.reset
				}
				if r.note(&res, start.Add(time.Duration(i)*time.Minute)) {
					got++
				}
			}
			if got != tc.want {
				t.Fatalf("reported %d times, want %d", got, tc.want)
			}
		})
	}
}
