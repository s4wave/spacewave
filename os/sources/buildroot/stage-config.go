package os_sources_buildroot

import (
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// StageConfig supplies the Buildroot output archives, pinned SHA-256 digests,
// optional packages-file-list.txt ownership map, and Forge Sandbox toolroot.
type StageConfig struct {
	// RoleArchives maps each owned OutputRole to its staged tar archive bytes
	// (for example, base_root -> rootfs.tar, kernel -> kernel.tar, modules ->
	// modules.tar, bootloader -> boot.tar).
	RoleArchives map[os_sources.OutputRole][]byte
	// RoleArchiveDigests maps each OutputRole to its expected SHA-256 hex digest.
	RoleArchiveDigests map[os_sources.OutputRole]string
	// PackagesFileList optionally holds Buildroot's target/packages-file-list.txt
	// ("<pkg>,<relpath>") for exact per-file ownership attribution.
	PackagesFileList []byte
	// ToolRoot optionally configures a non-host Forge Sandbox toolroot when
	// executing staging through a live Forge bwrap Worker.
	ToolRoot *forge_sandbox.SandboxRoot
}
