package backup_restore

// StageSummary summarizes the execution of one stage in a restore Result.
type StageSummary struct {
	// Stage identifies which of the 6 stages this summary covers.
	Stage StageID
	// Status is the stage status after this run.
	Status StageStatus
	// SkippedByResume is true when the stage was already complete in the checkpoint.
	SkippedByResume bool
	// RestoredCount is the count of items restored during this run.
	RestoredCount int
	// Warnings lists non-fatal warnings produced by the stage.
	Warnings []string
	// WaitingSpaces lists closed-Space folders skipped during Stage 6.
	WaitingSpaces []WaitingSpaceFolder
	// DisplacedFiles lists existing dotfiles moved to the displaced backup dir.
	DisplacedFiles []DisplacedFile
}
