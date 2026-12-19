package os_sources

// FileOwnership maps one staged filesystem path to its owning provider and
// package.
type FileOwnership struct {
	// Path is the clean slash-separated path relative to root (no leading slash).
	Path string
	// Provider identifies which source provider staged this path.
	Provider ProviderKind
	// Package identifies which package within Provider owns this path.
	Package string
	// IsDir reports whether the path is a directory.
	IsDir bool
	// IsSymlink reports whether the path is a symbolic link.
	IsSymlink bool
	// SymlinkTarget holds the raw link target when IsSymlink is true.
	SymlinkTarget string
	// Size is the regular file byte size.
	Size int64
	// Mode is the POSIX file mode bits.
	Mode uint32
	// SHA256 is the hex SHA-256 digest of regular file contents.
	SHA256 string
}
