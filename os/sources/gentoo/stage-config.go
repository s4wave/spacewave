package os_sources_gentoo

import forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"

// StageConfig supplies the pinned Gentoo binary package archives (.gpkg.tar or
// compressed tarballs) and optional Forge Sandbox toolroot for staging.
type StageConfig struct {
	// PackageBlobs maps PackageEntry.Path (or CPV) to raw binary package bytes.
	PackageBlobs map[string][]byte
	// ToolRoot optionally configures a non-host Forge Sandbox toolroot when
	// staging through a live Forge bwrap Worker.
	ToolRoot *forge_sandbox.SandboxRoot
}
