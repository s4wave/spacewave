package backup_gitscan

import "time"

// ScanOptions configures bounded-concurrency Git scanning.
type ScanOptions struct {
	// MaxConcurrency bounds concurrent git inspections. Zero uses DefaultWorkerLimit.
	MaxConcurrency int
	// RepoTimeout bounds inspection time per repository. Zero uses DefaultRepoTimeout.
	RepoTimeout time.Duration
	// PersonalSpaceID excludes references that point back into the backup Space itself.
	PersonalSpaceID string
}
