package backup_macos_brew

// CaptureOptions configures Homebrew Brewfile capture.
type CaptureOptions struct {
	// RequireBrew returns an error instead of a warning when brew is absent.
	RequireBrew bool
	// ExtraArgs appends additional arguments to brew bundle dump.
	ExtraArgs []string
}
