package os_sources_debian

import os_sources "github.com/s4wave/spacewave/os/sources"

// ResolveConfig provides the pinned Debian APT snapshot metadata and requested
// package selection required before solving begins.
type ResolveConfig struct {
	// Snapshot pins the repository URI, suite, component, revision, and keyring.
	Snapshot os_sources.RepoSnapshotPin
	// InRelease holds the clearsigned InRelease document bytes when used.
	InRelease []byte
	// Release holds the unsigned Release document bytes paired with ReleaseSig.
	Release []byte
	// ReleaseSig holds the detached signature over Release when InRelease is unset.
	ReleaseSig []byte
	// PackagesIndexPath names the index path in Release (for example,
	// "main/binary-amd64/Packages" or "main/binary-amd64/Packages.gz").
	PackagesIndexPath string
	// PackagesIndexRaw holds the raw (plain, gzip, or zstd) Packages index bytes.
	PackagesIndexRaw []byte
	// RequestedPackages lists top-level Debian binary packages to install.
	RequestedPackages []string
	// PinnedArtifacts optionally pins exact SHA-256 digests for specific package
	// names beyond the signed Packages index.
	PinnedArtifacts map[string]os_sources.ArtifactPin
	// ContainerImageDigest pins the Forge Sandbox runtime image digest.
	ContainerImageDigest string
}
