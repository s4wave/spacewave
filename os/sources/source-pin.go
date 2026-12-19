package os_sources

// SourcePin holds the complete set of pinned inputs a provider requires before
// solving. Unpinned inputs are rejected before execution.
type SourcePin struct {
	// Provider identifies the owning source provider.
	Provider ProviderKind
	// Snapshots lists all pinned repository, external tree, or layer snapshots.
	Snapshots []RepoSnapshotPin
	// Artifacts lists explicitly pinned package or source archives.
	Artifacts []ArtifactPin
	// ConfigDigest pins the effective configuration digest (defconfig, USE flags,
	// profile, or package selection).
	ConfigDigest string
	// ToolchainPin pins the compiler/libc tuple (for example, CHOST or Buildroot
	// toolchain digest).
	ToolchainPin string
	// ContainerImageDigest pins the Forge Sandbox runtime image digest.
	ContainerImageDigest string
}
