package backup_macos_launchagent

// CaptureOptions configures user LaunchAgent plist capture.
type CaptureOptions struct {
	// HomeDir is the user home directory containing Library/LaunchAgents.
	HomeDir string
	// IncludeAppleLabels retains com.apple.* agents when true.
	IncludeAppleLabels bool
	// Previous maps prior captured agents by Filename for (mtime, size) reuse.
	Previous map[string]Agent
	// ForceFullExport re-reads every agent plist even when (mtime, size) is unchanged.
	ForceFullExport bool
}
