package backup_macos_toolchain

// RestoreOptions configures toolchain restore behavior.
type RestoreOptions struct {
	// DryRun records the commands that would run without executing installs.
	DryRun bool
	// PinVersions appends recorded versions when installing global packages.
	PinVersions bool
}
