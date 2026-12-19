package os_sources

import "time"

// TarImportOptions controls fail-closed ELF/ABI verification, bounded
// streaming limits, and ownership attribution while importing a staged tar
// archive into UnixFS.
type TarImportOptions struct {
	// Provider names the source provider owning the imported archive.
	Provider ProviderKind
	// DefaultPackage names the fallback package owner for files without a
	// per-path owner mapping.
	DefaultPackage string
	// PathPackageOwners optionally maps clean root-relative path to package name.
	PathPackageOwners map[string]string
	// ExpectedArch enforces ELF architecture checks on every ELF binary in tar.
	ExpectedArch Arch
	// ExpectedABI enforces ELF dynamic-linker ABI checks on every ELF binary.
	ExpectedABI UserspaceABI
	// Limits bounds single-file, aggregate, metadata, and entry counts. Zero
	// fields fall back to DefaultStageLimits.
	Limits StageLimits
	// Timestamp fixes UnixFS mtime for reproducible root hashes.
	Timestamp time.Time
}
