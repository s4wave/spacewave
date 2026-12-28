package sandbox_kvmqemu

import (
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
)

// Config configures a kvm-qemu SandboxRuntime, including optional Hydra/World
// checkpoint storage for live QMP RAM and O(1) overlay Snapshot/Restore.
type Config struct {
	// BaseDir holds per-instance runtime directories (qmp.sock, qemu.pid, serial.log).
	BaseDir string
	// Consent checks local DevicePolicy before starting a VM.
	Consent forge_sandbox.PolicyConsent
	// HostPaths is the Device's allowlist of host paths a VM may bind. Nil refuses
	// every host path.
	HostPaths *sandbox_mountpolicy.HostPaths
	// ProbeHost probes KVM, QEMU, nested KVM, and desktop host lock state.
	ProbeHost HostProbeFunc
	// CheckpointStore enables live QMP RAM and O(1) overlay Snapshot/Restore.
	CheckpointStore *checkpoint.Store
	// RenderNode is the DRM render node a guest's display may use, none when
	// empty.
	RenderNode string
}
