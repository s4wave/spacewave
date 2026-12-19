package os_sources_skiffos

import os_sources_buildroot "github.com/s4wave/spacewave/os/sources/buildroot"

// StageConfig wraps the Buildroot StageConfig plus composed SkiffOS overlays
// applied into disposable staged roots.
type StageConfig struct {
	// Buildroot holds the underlying Buildroot staged role archives and digests.
	Buildroot os_sources_buildroot.StageConfig
}
