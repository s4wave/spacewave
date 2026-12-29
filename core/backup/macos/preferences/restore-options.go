package backup_macos_preferences

// RestoreOptions configures cfprefsd-safe defaults import for user-picked domains.
type RestoreOptions struct {
	// HomeDir is the user home directory used to verify no symlinks exist in Library/Preferences.
	HomeDir string
	// Selected optionally filters the provided domains slice to only those explicitly picked.
	Selected map[DomainKey]bool
	// SkipRunningApps skips importing domains whose bundle ID is currently running.
	SkipRunningApps bool
	// SkipRunningCheck disables probing lsappinfo for running apps before import.
	SkipRunningCheck bool
	// RunningApps optionally supplies pre-discovered running bundle IDs instead of running lsappinfo.
	RunningApps map[string]struct{}
	// FailOnSymlink returns ErrSymlinkTarget when a target plist path is a symlink.
	FailOnSymlink bool
	// DryRun validates picked domains and checks running apps without invoking defaults import.
	DryRun bool
}
