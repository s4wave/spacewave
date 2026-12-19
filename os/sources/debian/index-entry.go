// Package os_sources_debian implements reproducible Debian APT repository
// resolution, cryptographic signature and hash verification, and disposable
// sandboxed dpkg staging into Space UnixFS artifacts.
package os_sources_debian

// IndexEntry holds one signed checksum record from a Debian Release file's
// SHA256 or SHA512 section.
type IndexEntry struct {
	// Path is the repository-relative index path (for example,
	// "main/binary-amd64/Packages").
	Path string
	// Size is the expected byte length recorded in Release.
	Size int64
	// Digest is the lowercase hex digest recorded in Release.
	Digest string
}
