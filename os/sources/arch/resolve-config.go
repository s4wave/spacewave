package os_sources_arch

import os_sources "github.com/s4wave/spacewave/os/sources"

// ResolveConfig provides the pinned Arch Linux repository snapshot, signed
// pacman sync DB (.db.tar.gz or .db.tar.zst + signature), and requested
// package set required before solving a coherent pacman transaction.
type ResolveConfig struct {
	// Snapshot pins the repository mirror/archive snapshot, suite (e.g. "core"),
	// revision, and trusted keyring.
	Snapshot os_sources.RepoSnapshotPin
	// SyncDBRaw holds the raw pacman sync database tarball bytes.
	SyncDBRaw []byte
	// SyncDBSig holds the detached signature over SyncDBRaw verified against
	// Snapshot.Keyring.
	SyncDBSig []byte
	// AllowUnsignedSyncDBWithSignedPackages permits an unsigned pacman sync DB
	// when every resolved package carries a valid base64 %PGPSIG% verified
	// against Snapshot.Keyring during StagePlan.
	AllowUnsignedSyncDBWithSignedPackages bool
	// SyncDBSHA256 optionally pins the lowercase hex SHA-256 digest of SyncDBRaw.
	SyncDBSHA256 string
	// RequestedPackages lists top-level Arch package names to install.
	RequestedPackages []string
	// PinnedArtifacts optionally pins exact SHA-256 digests for specific packages.
	PinnedArtifacts map[string]os_sources.ArtifactPin
	// ContainerImageDigest pins the Forge Sandbox staging container digest.
	ContainerImageDigest string
}
