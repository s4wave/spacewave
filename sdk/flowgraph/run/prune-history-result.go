package flowgraph_run

// PruneHistoryResult summarizes one PruneStandingHistory pass.
type PruneHistoryResult struct {
	// TotalTasks is the number of Tasks linked to the run's Job at scan start.
	TotalTasks int
	// EligibleTasks is the number of Tasks eligible for deletion (in DryRun) or
	// actually deleted (otherwise).
	EligibleTasks int
	// PrunedTasks is the number of Forge Tasks deleted (zero in DryRun).
	PrunedTasks int
	// PrunedObjects is the total World objects deleted across Task, Target,
	// Pass, Execution, and Failure objects (zero in DryRun).
	PrunedObjects int
	// SkippedPinned counts candidate Tasks skipped because the run or an active
	// child run still references the Task or its Failure object.
	SkippedPinned int
	// SkippedUnsettled counts candidate Tasks skipped because the Task, a Pass,
	// or an Execution is incomplete, unretired, or still carries keypair demand.
	SkippedUnsettled int
	// SkippedExternalRef counts candidate Tasks skipped because an external
	// object holds an incoming graph quad or an unexpected type occupies a
	// sibling key.
	SkippedExternalRef int
	// SkippedNonSequence counts Job Tasks whose key does not match a<N>.
	SkippedNonSequence int
	// WatermarkSeq is the run's durable FlowgraphRun.NextActivationSeq observed
	// or written during the pass.
	WatermarkSeq uint64
}
