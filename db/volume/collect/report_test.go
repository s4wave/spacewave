package volume_collect

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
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

// TestAbsentReport checks that absent front blocks are named when they change
// and once an interval while they stay, that a call that ends no pass is silent,
// and that a pass without any starts over.
func TestAbsentReport(t *testing.T) {
	// Build two distinct refs.
	refs := make([]*block.BlockRef, 2)
	for i, data := range []string{"a", "b"} {
		ref, err := block.BuildBlockRef([]byte(data), nil)
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = ref
	}

	// Note each proof at its minute.
	var a absentReport
	start := time.Unix(1000, 0)
	for i, step := range []struct {
		minute int
		sample []*block.BlockRef
		// midPass marks a call that ended no pass.
		midPass bool
		want    bool
	}{
		{minute: 1, sample: refs[:1], want: true},
		{minute: 2, sample: refs[:1], want: false},
		{minute: 3, midPass: true, want: false},
		{minute: 4, sample: refs[:1], want: false},
		{minute: 5, sample: refs, want: true},
		{minute: 64, sample: refs, want: false},
		{minute: 65, sample: refs, want: true},
		{minute: 66, want: false},
		{minute: 67, sample: refs, want: true},
	} {
		missing := &block_gc.FrontMissing{Count: uint64(len(step.sample)), Sample: step.sample}
		if step.midPass {
			missing = nil
		}
		if got := a.note(missing, start.Add(time.Duration(step.minute)*time.Minute)); got != step.want {
			t.Fatalf("step %d reported %v, want %v", i, got, step.want)
		}
	}
}
