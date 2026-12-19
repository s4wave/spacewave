package os_sources_arch

import forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"

// StageConfig supplies the pinned Arch .pkg.tar.zst / .pkg.tar.gz archives,
// optional per-package detached signatures, and optional Forge Sandbox toolroot.
type StageConfig struct {
	// PackageBlobs maps PackageEntry.Filename (or Name) to .pkg.tar.* bytes.
	PackageBlobs map[string][]byte
	// PackageSigs optionally maps PackageEntry.Filename (or Name) to detached
	// package signatures verified against Snapshot.Keyring before unpacking.
	PackageSigs map[string][]byte
	// ToolRoot optionally configures a non-host Forge Sandbox toolroot when
	// staging through a live Forge bwrap Worker.
	ToolRoot *forge_sandbox.SandboxRoot
}
