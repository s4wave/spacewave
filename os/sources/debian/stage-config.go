package os_sources_debian

import forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"

// StageConfig supplies the pinned .deb binary archive payloads and optional
// Forge Sandbox toolroot used during reproducible dpkg staging.
type StageConfig struct {
	// DebBlobs maps package Filename (or package Name) to raw .deb archive bytes.
	DebBlobs map[string][]byte
	// ToolRoot optionally configures the non-host Forge Sandbox toolroot when
	// executing dpkg-deb / staging inside a live Forge bwrap Worker.
	ToolRoot *forge_sandbox.SandboxRoot
	// KernelPackagePrefix optionally identifies kernel packages (defaults to
	// "linux-image-").
	KernelPackagePrefix string
}
