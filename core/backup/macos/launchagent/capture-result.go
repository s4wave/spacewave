package backup_macos_launchagent

import backup_macos "github.com/s4wave/spacewave/core/backup/macos"

// CaptureResult holds captured LaunchAgents, reuse counts, and warnings.
type CaptureResult struct {
	// Agents lists captured user LaunchAgents sorted by Filename.
	Agents []Agent
	// ReusedCount is the number of unchanged agents carried forward from Previous.
	ReusedCount int
	// SkippedCount is the number of symlinks, unreadable files, or filtered agents skipped.
	SkippedCount int
	// Warnings lists non-fatal issues recorded during LaunchAgent discovery.
	Warnings []backup_macos.Warning
}
