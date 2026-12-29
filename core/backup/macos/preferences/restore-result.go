package backup_macos_preferences

import backup_macos "github.com/s4wave/spacewave/core/backup/macos"

// RestoreResult summarizes a cfprefsd-safe preference restore pass.
type RestoreResult struct {
	// DryRun reports whether no defaults import commands were executed.
	DryRun bool
	// ImportedKeys lists every domain successfully imported via defaults import.
	ImportedKeys []DomainKey
	// PlannedCount is the number of domains validated for import during dry-run.
	PlannedCount int
	// SkippedUnselectedCount is the number of domains omitted because Selected did not include them.
	SkippedUnselectedCount int
	// SkippedRunningCount is the number of domains skipped because their target app was running.
	SkippedRunningCount int
	// SkippedSymlinkCount is the number of domains skipped because the target plist was a symlink.
	SkippedSymlinkCount int
	// FailedCount is the number of picked domains whose defaults import failed.
	FailedCount int
	// Warnings lists running-app, symlink, and import failure warnings.
	Warnings []backup_macos.Warning
}
