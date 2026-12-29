package backup_macos_launchagent

// RestoreOptions configures writing LaunchAgent plists and bootstrapping via launchctl.
type RestoreOptions struct {
	// HomeDir is the user home directory receiving Library/LaunchAgents plists.
	HomeDir string
	// UID overrides os.Getuid() when constructing the launchctl gui/<uid> target domain.
	UID int
	// ReplaceExisting runs launchctl bootout before retrying bootstrap when already loaded.
	ReplaceExisting bool
	// SkipBootstrap writes the plist files without running launchctl bootstrap.
	SkipBootstrap bool
	// FailOnSymlink returns ErrSymlinkTarget when a target plist path is a symlink.
	FailOnSymlink bool
	// DryRun validates filenames and XML payloads without writing files or calling launchctl.
	DryRun bool
}
