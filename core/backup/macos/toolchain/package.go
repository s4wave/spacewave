package backup_macos_toolchain

// Package records one globally installed language CLI tool.
type Package struct {
	// Name is the package or crate identifier.
	Name string
	// Version is the captured version string without a leading v, if known.
	Version string
}
