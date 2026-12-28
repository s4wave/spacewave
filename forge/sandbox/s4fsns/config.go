//go:build !tinygo && !js && !wasip1

package sandbox_s4fsns

import (
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
)

// Config configures an s4fs-ns SandboxRuntime, including optional Hydra/World
// checkpoint storage for O(1) CoW overlay Snapshot/Restore.
type Config struct {
	// MountBaseDir is the parent directory for ephemeral s4fs mountpoints.
	MountBaseDir string
	// Consent checks local DevicePolicy before starting a sandbox.
	Consent forge_sandbox.PolicyConsent
	// HostPaths is the Device's allowlist of host paths a sandbox may bind. Nil
	// refuses every host path.
	HostPaths *sandbox_mountpolicy.HostPaths
	// CheckpointStore enables O(1) CoW overlay Snapshot/Restore.
	CheckpointStore *checkpoint.Store
}
