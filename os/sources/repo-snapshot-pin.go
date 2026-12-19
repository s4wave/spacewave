package os_sources

// RepoSnapshotPin pins an immutable distribution repository or source tree
// snapshot before solving begins.
type RepoSnapshotPin struct {
	// Name identifies this repository or tree (for example, "debian-bookworm-main"
	// or "skiffos-upstream").
	Name string
	// URI is the canonical mirror, git URL, or Space object key for this snapshot.
	URI string
	// Suite names the distribution suite or branch (for example, "bookworm",
	// "core", or "default/linux/amd64/23.0").
	Suite string
	// Component names the repository component or overlay when applicable.
	Component string
	// Revision pins the git commit SHA, snapshot timestamp, or Release digest.
	Revision string
	// MetadataDigest pins the expected SHA-256 hex digest of the signed repository
	// metadata (Release, InRelease, sync DB, Manifest, or show-info).
	MetadataDigest string
	// Keyring pins the trusted public keys for signature verification.
	Keyring []KeyringPin
}
