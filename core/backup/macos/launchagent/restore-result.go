package backup_macos_launchagent

import backup_macos "github.com/s4wave/spacewave/core/backup/macos"

// RestoreResult summarizes a LaunchAgent restore pass.
type RestoreResult struct {
	// DryRun reports whether no files were written and launchctl was not called.
	DryRun bool
	// PlannedCount is the number of LaunchAgents validated during dry-run.
	PlannedCount int
	// WrittenCount is the number of regular plist files written to ~/Library/LaunchAgents.
	WrittenCount int
	// BootstrappedCount is the number of LaunchAgents bootstrapped with launchctl.
	BootstrappedCount int
	// FailedBootstrapCount is the number of LaunchAgents whose launchctl bootstrap failed.
	FailedBootstrapCount int
	// Warnings lists skipped symlinks and launchctl bootstrap failures.
	Warnings []backup_macos.Warning
}
