package backup_gitscan

import s4wave_backup "github.com/s4wave/spacewave/sdk/backup"

// ScanResult collects delegated Space checkouts, standalone Git checkouts,
// and oldest-first unpushed-work warnings across all scanned repositories.
type ScanResult struct {
	// Delegated lists checkouts backed by another Space, sorted by path.
	Delegated []*s4wave_backup.DelegatedFolder
	// Checkouts lists non-Space Git checkouts and submodules, sorted by path.
	Checkouts []*s4wave_backup.GitCheckoutRecord
	// Warnings lists checkouts with uncommitted edits, untracked files, unpushed
	// commits, or scan errors, sorted oldest first.
	Warnings []*s4wave_backup.GitWorkWarning
}
