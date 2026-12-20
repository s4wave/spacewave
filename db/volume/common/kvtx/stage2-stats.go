package kvtx

import "sync/atomic"

// stage2Counters tracks process-wide Stage 2 online front-walk progress and
// queue backlog across all Volumes using lock-free atomics.
var stage2Counters struct {
	// activePasses is the number of Volumes currently mid-flight in Stage 2.
	activePasses atomic.Int64
	// remainingWalkers is the sum of queued Stage 2 walkers across active passes.
	remainingWalkers atomic.Int64
	// frontBacklog is the estimated remaining unproved front entries across
	// active Stage 2 passes.
	frontBacklog atomic.Int64
	// slices counts Stage 2 walk slices executed since process start.
	slices atomic.Uint64
	// eligibleVisits counts Stage 2 block visits (FrontProof.Read) executed.
	eligibleVisits atomic.Uint64
	// provedBlocks counts blocks proved by Stage 2 (FrontProof.Proved).
	provedBlocks atomic.Uint64
	// totalSliceDurationUs is the cumulative Stage 2 slice duration in microseconds.
	totalSliceDurationUs atomic.Uint64
}

// Stage2Stats is a snapshot of process-wide Stage 2 online front-walk
// progress, duration, and active queue backlog.
type Stage2Stats struct {
	// ActivePasses is the number of active Stage 2 passes currently running.
	ActivePasses int64
	// RemainingWalkers is the number of queued walkers across active passes.
	RemainingWalkers int64
	// FrontBacklog is the estimated remaining unproved front entries.
	FrontBacklog int64
	// Slices counts Stage 2 slices executed since process start.
	Slices uint64
	// EligibleVisits counts eligible block visits executed in Stage 2.
	EligibleVisits uint64
	// ProvedBlocks counts blocks proved by Stage 2.
	ProvedBlocks uint64
	// TotalSliceDurationUs is the cumulative slice execution time in microseconds.
	TotalSliceDurationUs uint64
}

// SharedStage2Stats returns a lock-free snapshot of process-wide Stage 2
// collector progress and active backlog.
func SharedStage2Stats() Stage2Stats {
	return Stage2Stats{
		ActivePasses:         stage2Counters.activePasses.Load(),
		RemainingWalkers:     stage2Counters.remainingWalkers.Load(),
		FrontBacklog:         stage2Counters.frontBacklog.Load(),
		Slices:               stage2Counters.slices.Load(),
		EligibleVisits:       stage2Counters.eligibleVisits.Load(),
		ProvedBlocks:         stage2Counters.provedBlocks.Load(),
		TotalSliceDurationUs: stage2Counters.totalSliceDurationUs.Load(),
	}
}
