package os_sources_gentoo

import os_sources "github.com/s4wave/spacewave/os/sources"

// ResolveConfig provides the pinned Gentoo Portage snapshot, profile, USE
// flags, CHOST/toolchain pin, signed binhost Packages index, and requested
// package atoms required before solving begins.
type ResolveConfig struct {
	// Snapshot pins the Portage tree / binhost revision, URI, and keyring.
	Snapshot os_sources.RepoSnapshotPin
	// ProfilePath pins the Gentoo profile (for example,
	// "default/linux/amd64/23.0").
	ProfilePath string
	// CHOST pins the target toolchain tuple (for example,
	// "x86_64-pc-linux-gnu" or "x86_64-pc-linux-musl").
	CHOST string
	// USEFlags lists active profile and user USE flags for conditional RDEPEND
	// evaluation.
	USEFlags []string
	// PackagesIndexSigned holds a clearsigned Packages index when used.
	PackagesIndexSigned []byte
	// PackagesIndexRaw holds the unsigned Packages index paired with PackagesIndexSig.
	PackagesIndexRaw []byte
	// PackagesIndexSig holds the detached signature over PackagesIndexRaw.
	PackagesIndexSig []byte
	// VerifyGPKGSignatures enables per-archive GLEP 78 OpenPGP signature
	// verification during staging when the binhost publishes an unsigned
	// Packages index (for example, official Gentoo 23.0 binhosts).
	VerifyGPKGSignatures bool
	// PackagesIndexSHA256 optionally pins the lowercase hex SHA-256 digest of
	// PackagesIndexRaw when non-empty.
	PackagesIndexSHA256 string
	// ManifestRaw holds optional Portage Manifest bytes verified against binaries.
	ManifestRaw []byte
	// RequestedAtoms lists top-level Gentoo atoms (for example, "sys-apps/busybox").
	RequestedAtoms []string
	// PinnedArtifacts optionally pins exact SHA-256 or BLAKE2b digests per CPV.
	PinnedArtifacts map[string]os_sources.ArtifactPin
	// ContainerImageDigest pins the Forge Sandbox staging container digest.
	ContainerImageDigest string
}
