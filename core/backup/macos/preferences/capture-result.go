package backup_macos_preferences

import backup_macos "github.com/s4wave/spacewave/core/backup/macos"

// CaptureResult holds captured preference domains, incremental counts, and warnings.
type CaptureResult struct {
	// Domains lists all captured and reused domains sorted by Scope and Domain.
	Domains []Domain
	// ExportedCount is the number of domains exported via defaults during this pass.
	ExportedCount int
	// ReusedCount is the number of unchanged domains carried forward without running defaults.
	ReusedCount int
	// SkippedCount is the number of domains skipped due to symlinks, errors, or permissions.
	SkippedCount int
	// Warnings lists non-fatal unreadable, symlinked, or failed-export domains.
	Warnings []backup_macos.Warning
}
