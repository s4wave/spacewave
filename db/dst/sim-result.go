package dst

// SimResult summarizes a completed or failed deterministic simulation run.
type SimResult struct {
	// Seed is the single PRNG seed that drove this run.
	Seed uint64
	// StepsCompleted counts workload steps completed without error.
	StepsCompleted int
	// BlocksCreated counts distinct content-addressed blocks landed.
	BlocksCreated int
	// BlocksReclaimed counts unpinned blocks freed by block_gc.Collector.
	BlocksReclaimed int
	// Recoveries counts post-fault s4db reopen recoveries executed.
	Recoveries int
	// AuditsRun counts production block_gc.Audit passes executed.
	AuditsRun int
	// TraceStates counts JSONL states emitted to the trace sink.
	TraceStates int
	// Faults holds cumulative mutation and injected-fault counters.
	Faults FaultStats
	// FailureStep is the 1-based step index where an invariant failed, or -1.
	FailureStep int
	// FailureKind classifies the detected invariant violation.
	FailureKind string
	// FailureMessage carries the human-readable failure diagnostic.
	FailureMessage string
}
