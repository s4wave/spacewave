// Package os_sources_buildroot implements direct Buildroot system source
// resolution (parsing real make show-info JSON via fastjson, validating
// defconfig/toolchain arch and ABI, and preserving source Kconfig editing) and
// disposable sandboxed staging into Space UnixFS artifacts.
package os_sources_buildroot

import os_sources "github.com/s4wave/spacewave/os/sources"

// ResolveConfig holds the pinned Buildroot source tree, external trees,
// toolchain, defconfig, Linux config, and show-info JSON required before solving.
type ResolveConfig struct {
	// BuildrootSnapshot pins the Buildroot repository revision and digest.
	BuildrootSnapshot os_sources.RepoSnapshotPin
	// ExternalTrees lists pinned BR2_EXTERNAL external tree snapshots in order.
	ExternalTrees []os_sources.RepoSnapshotPin
	// ToolchainPin pins the Buildroot toolchain tuple or digest.
	ToolchainPin string
	// DefconfigRaw holds the resolved Buildroot .config / defconfig bytes.
	DefconfigRaw []byte
	// DefconfigDigest pins the expected SHA-256 hex digest of DefconfigRaw.
	DefconfigDigest string
	// LinuxConfigRaw holds the resolved Linux kernel .config bytes when a kernel
	// is built from source.
	LinuxConfigRaw []byte
	// LinuxConfigDigest pins the expected SHA-256 hex digest of LinuxConfigRaw
	// when LinuxConfigRaw is provided.
	LinuxConfigDigest string
	// KernelRelease holds the resolved Linux kernel release string (for example,
	// "6.12.0-skiff").
	KernelRelease string
	// ShowInfoJSON holds the real Buildroot "make show-info" JSON output.
	ShowInfoJSON []byte
	// ShowInfoDigest pins the expected SHA-256 hex digest of ShowInfoJSON.
	ShowInfoDigest string
	// BootProtocol declares the board boot protocol supplied by Buildroot images.
	BootProtocol os_sources.BootProtocol
	// ContainerImageDigest pins the Forge Sandbox build/stage container digest.
	ContainerImageDigest string
}
