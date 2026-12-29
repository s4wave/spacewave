package backup_macos_toolchain

import backup_macos "github.com/s4wave/spacewave/core/backup/macos"

// RestoreResult summarizes a toolchain manifest restore pass.
type RestoreResult struct {
	// DryRun reports whether no install commands were executed.
	DryRun bool
	// PlannedCommands lists every command planned for execution in order.
	PlannedCommands []backup_macos.CommandRequest
	// ExecutedCount is the number of install commands that succeeded.
	ExecutedCount int
	// FailedCount is the number of install commands that failed with a warning.
	FailedCount int
	// Warnings lists missing toolchain binaries, version mismatches, or install failures.
	Warnings []backup_macos.Warning
}
