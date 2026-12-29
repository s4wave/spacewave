package backup_restore

// Result summarizes a finished or partially completed restore execution.
type Result struct {
	// Outcome is OutcomeRestored when all stages and Spaces succeeded, or
	// OutcomePartiallyRestored when one or more closed Spaces are waiting.
	Outcome Outcome
	// SnapshotID identifies the restored snapshot.
	SnapshotID string
	// BackupSpaceID identifies the Personal Backup Space.
	BackupSpaceID string
	// MachineName is the human-readable name of the backed-up machine.
	MachineName string
	// HomeDir is the canonical target home directory.
	HomeDir string
	// CheckpointPath is the persisted restore checkpoint path.
	CheckpointPath string
	// DisplacedBackupDir is the timestamped backup directory holding displaced dotfiles, if any.
	DisplacedBackupDir string
	// Stages lists the outcome of each of the 6 stages in order.
	Stages []StageSummary
	// DisplacedFiles lists all existing dotfiles backed up before replacement.
	DisplacedFiles []DisplacedFile
	// WaitingSpaces lists delegated folders waiting on closed owning Spaces.
	WaitingSpaces []WaitingSpaceFolder
	// ManualActions lists post-restore actions for the user (hardware keys, closed Spaces).
	ManualActions []ManualAction
	// Warnings aggregates non-fatal warnings across all stages.
	Warnings []string
	// LostDeviceKey identifies the lost Device that may be retired now.
	LostDeviceKey string
}
