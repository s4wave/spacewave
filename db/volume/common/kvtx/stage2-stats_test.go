package kvtx

import (
	"context"
	"errors"
	"testing"
	"time"

	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// TestStage2StatsGaugesAndCounters verifies that Stage 2 collector gauges track
// active passes, walkers, and backlog across slices and return cleanly to zero
// on both normal completion and error exit.
func TestStage2StatsGaugesAndCounters(t *testing.T) {
	// Capture baseline counters and construct a standalone frontProvers harness.
	before := SharedStage2Stats()
	vol := &Volume{}
	f := &vol.fronts
	f.passFrontSeen = 10
	f.passProved = 2

	// Open a two-walker pass and verify active gauges reflect the queued work.
	sliceCalls := 0
	openers := []*frontWalkOpener{
		{open: func(context.Context) (block_gc.FrontWalkFunc, error) {
			return func(context.Context, *block_gc.ListRebuild, time.Duration) (block_gc.FrontProof, error) {
				sliceCalls++
				if sliceCalls == 1 {
					return block_gc.FrontProof{Read: 5, Proved: 3, Next: frontWalkContinue}, nil
				}
				return block_gc.FrontProof{Read: 4, Proved: 2}, nil
			}, nil
		}},
		{open: func(context.Context) (block_gc.FrontWalkFunc, error) {
			return func(context.Context, *block_gc.ListRebuild, time.Duration) (block_gc.FrontProof, error) {
				return block_gc.FrontProof{Read: 3, Proved: 1}, nil
			}, nil
		}},
	}
	if err := f.openWalkPass(context.Background(), openers, time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}

	// Verify openWalkPass published active pass, two walkers, and backlog of 8.
	mid := SharedStage2Stats()
	if mid.ActivePasses-before.ActivePasses != 1 || mid.RemainingWalkers-before.RemainingWalkers != 2 || mid.FrontBacklog-before.FrontBacklog != 8 {
		t.Fatalf("unexpected open gauges: %+v vs before %+v", mid, before)
	}

	// Run all three slices across both walkers and confirm gauges return to zero.
	for i := range 3 {
		if _, err := vol.runStage2Slice(context.Background(), nil); err != nil {
			t.Fatalf("slice %d: %v", i, err)
		}
	}
	after := SharedStage2Stats()
	if after.ActivePasses != before.ActivePasses || after.RemainingWalkers != before.RemainingWalkers || after.FrontBacklog != before.FrontBacklog {
		t.Fatalf("gauges did not return to baseline: after=%+v before=%+v", after, before)
	}
	if after.Slices-before.Slices != 3 || after.EligibleVisits-before.EligibleVisits != 12 || after.ProvedBlocks-before.ProvedBlocks != 6 {
		t.Fatalf("unexpected slice counters: after=%+v before=%+v", after, before)
	}

	// Verify a walker error clears all active gauges cleanly.
	boom := errors.New("injected walk error")
	f.passFrontSeen = 5
	f.passProved = 0
	errOpeners := []*frontWalkOpener{
		{open: func(context.Context) (block_gc.FrontWalkFunc, error) {
			return func(context.Context, *block_gc.ListRebuild, time.Duration) (block_gc.FrontProof, error) {
				return block_gc.FrontProof{Read: 2}, boom
			}, nil
		}},
	}
	if err := f.openWalkPass(context.Background(), errOpeners, time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := vol.runStage2Slice(context.Background(), nil); !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}

	// Confirm error exit zeroed gauges while counting the attempted slice.
	afterErr := SharedStage2Stats()
	if afterErr.ActivePasses != before.ActivePasses || afterErr.RemainingWalkers != before.RemainingWalkers || afterErr.FrontBacklog != before.FrontBacklog {
		t.Fatalf("gauges leaked on error: afterErr=%+v before=%+v", afterErr, before)
	}
	if afterErr.Slices-after.Slices != 1 || afterErr.EligibleVisits-after.EligibleVisits != 2 {
		t.Fatalf("error slice not counted: afterErr=%+v after=%+v", afterErr, after)
	}
}
