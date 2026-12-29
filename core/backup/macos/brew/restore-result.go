package backup_macos_brew

import backup_macos "github.com/s4wave/spacewave/core/backup/macos"

// RestoreResult summarizes a Brewfile restore or dry-run validation pass.
type RestoreResult struct {
	// DryRun reports whether no packages were installed.
	DryRun bool
	// Document holds the parsed Brewfile validated before restore.
	Document *Document
	// PlannedCount is the number of entries scheduled for brew bundle install.
	PlannedCount int
	// SkippedCount is the number of entries skipped before install (such as unsigned-in mas items).
	SkippedCount int
	// ExitCode holds the brew bundle install exit code (0 on success or dry-run).
	ExitCode int
	// Warnings lists per-item deprecated, disabled, unsigned-in mas, or install warnings.
	Warnings []backup_macos.Warning
}
