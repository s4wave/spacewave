package os_sources

// ArtifactPin pins one binary package, tarball, or source archive by digest.
type ArtifactPin struct {
	// Name is the package or artifact identifier.
	Name string
	// Version is the pinned package version string.
	Version string
	// Filename is the relative path or archive filename within the snapshot.
	Filename string
	// SHA256 is the required lowercase hex SHA-256 digest of the artifact bytes.
	SHA256 string
	// SHA512 is an optional lowercase hex SHA-512 digest checked when present.
	SHA512 string
	// BLAKE2b is an optional lowercase hex BLAKE2b-512 digest (used by Gentoo
	// Portage Manifests) checked when present.
	BLAKE2b string
	// Signature holds an optional detached signature over the artifact bytes.
	Signature []byte
	// Size is the expected artifact byte size when positive.
	Size int64
}
