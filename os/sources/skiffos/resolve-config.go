package os_sources_skiffos

import (
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_buildroot "github.com/s4wave/spacewave/os/sources/buildroot"
)

// ResolveConfig holds the pinned SkiffOS repository snapshot, ordered layers,
// and underlying Buildroot pins required before composing and solving.
type ResolveConfig struct {
	// SkiffOSSnapshot pins the SkiffOS repository revision and digest.
	SkiffOSSnapshot os_sources.RepoSnapshotPin
	// Layers lists ordered SkiffOS configuration packages bottom-to-top.
	Layers []LayerSpec
	// Buildroot holds the underlying Buildroot pins (DefconfigRaw/Digest and
	// LinuxConfigRaw/Digest are filled automatically from composed layers).
	Buildroot os_sources_buildroot.ResolveConfig
}
