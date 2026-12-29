package backup_macos_brew

// RestoreOptions configures Homebrew Brewfile restore.
type RestoreOptions struct {
	// DryRun validates the Brewfile and checks mas sign-in without installing anything.
	DryRun bool
	// Upgrade omits --no-upgrade so installed formulae may upgrade during restore.
	Upgrade bool
	// RequireBrew returns an error instead of a warning when brew is absent.
	RequireBrew bool
	// SkipMasCheck skips running mas account before restoring Mac App Store entries.
	SkipMasCheck bool
	// FailOnError returns an error if brew bundle install exits non-zero.
	FailOnError bool
}
