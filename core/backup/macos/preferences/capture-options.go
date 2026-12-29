package backup_macos_preferences

// CaptureOptions configures preference domain discovery and incremental XML export.
type CaptureOptions struct {
	// HomeDir is the user home directory containing Library/Preferences.
	HomeDir string
	// HostUUID optionally selects the preferred ByHost file when multiple UUID files exist.
	HostUUID string
	// Previous maps prior snapshot domains by DomainKey for (mtime, size) reuse.
	Previous map[DomainKey]Domain
	// ForceFullExport bypasses (mtime, size) reuse and re-exports every discovered domain.
	ForceFullExport bool
	// IncludeDomains optionally restricts capture to the listed DomainKey entries.
	IncludeDomains map[DomainKey]bool
}
