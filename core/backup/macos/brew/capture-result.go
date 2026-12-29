package backup_macos_brew

import backup_macos "github.com/s4wave/spacewave/core/backup/macos"

// CaptureResult holds the captured Brewfile text, parsed entries, and warnings.
type CaptureResult struct {
	// Raw holds the exact Brewfile content emitted by brew bundle dump.
	Raw string
	// Document holds the dry-run parsed entries and digest of Raw.
	Document *Document
	// Warnings lists non-fatal conditions such as missing brew or sub-dumper fallbacks.
	Warnings []backup_macos.Warning
}
