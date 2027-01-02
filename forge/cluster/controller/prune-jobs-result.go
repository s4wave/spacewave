package cluster_controller

// PruneJobsResult summarizes one PruneCompletedJobs pass.
type PruneJobsResult struct {
	// TotalJobs is the number of Cluster Jobs in scope at scan start.
	TotalJobs int
	// EligibleJobs is the number of Jobs eligible for deletion (in DryRun) or
	// actually deleted (otherwise).
	EligibleJobs int
	// PrunedJobs is the number of Forge Jobs deleted (zero in DryRun).
	PrunedJobs int
	// PrunedObjects is the total World objects deleted across Job, Task,
	// Target, Pass, Execution, and released Git Allocation objects (zero in
	// DryRun).
	PrunedObjects int
	// SkippedActive counts Jobs skipped because they are active in a Cluster.
	SkippedActive int
	// SkippedRecent counts Jobs skipped because they fall inside the Retain
	// tail or are newer than MinAge.
	SkippedRecent int
	// SkippedFailed counts Jobs skipped because the Job or a Task failed and
	// IncludeFailed is false.
	SkippedFailed int
	// SkippedUnsettled counts Jobs skipped because the Job, a Task, a Pass, an
	// Execution, or a Git Allocation is incomplete, reactive, or still active.
	SkippedUnsettled int
	// SkippedExternalRef counts Jobs skipped because an owning object or
	// external graph reference pins the Job or one of its owned objects.
	SkippedExternalRef int
}
