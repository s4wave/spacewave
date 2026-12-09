package forge_sandbox

import (
	"slices"
	"strings"

	"github.com/pkg/errors"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
)

// Valid reports whether f is a defined non-unknown isolation floor.
func (f IsolationFloor) Valid() bool {
	return f >= IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP &&
		f <= IsolationFloor_ISOLATION_FLOOR_WASM_VM
}

// Meets reports whether offered satisfies required without ever downgrading.
func (f IsolationFloor) Meets(required IsolationFloor) bool {
	return f.Valid() && required.Valid() && f >= required
}

// EffectiveNetworkMode returns the spec's network mode, defaulting an unset
// mode to NETWORK_MODE_NONE.
func (s *SandboxSpec) EffectiveNetworkMode() NetworkMode {
	if s == nil || s.GetNetworkMode() == NetworkMode_NETWORK_MODE_UNKNOWN {
		return NetworkMode_NETWORK_MODE_NONE
	}
	return s.GetNetworkMode()
}

// PinnedBackendID returns the canonical backend identifier when the spec pins
// a backend-specific configuration oneof, or empty string otherwise.
func (s *SandboxSpec) PinnedBackendID() string {
	switch s.GetBackend().(type) {
	case *SandboxSpec_Bwrap:
		return BackendBwrap
	case *SandboxSpec_S4FsNs:
		return BackendS4fsNs
	case *SandboxSpec_Docker:
		return BackendDocker
	case *SandboxSpec_KvmQemu:
		return BackendKvmQemu
	case *SandboxSpec_WasmVm:
		return BackendWasmVm
	default:
		return ""
	}
}

// ResourceRequest builds the Forge runtime admission request for this spec on
// backendID, forwarding CPU, memory, and GPU card requests into the single
// forge/runtime capacity ledger.
func (s *SandboxSpec) ResourceRequest(backendID string) *forge_runtime.ResourceRequest {
	return &forge_runtime.ResourceRequest{
		MilliCpu:    s.GetMilliCpu(),
		MemoryBytes: s.GetMemoryBytes(),
		Backend:     backendID,
		Cards:       s.GetCapabilities().GetGpuCards(),
	}
}

// Validate checks that SandboxSpec declares a valid isolation floor, network
// mode, entrypoint, mounts, capacity, and capabilities.
func (s *SandboxSpec) Validate() error {
	// Require a non-nil spec with a valid isolation floor and capacity request.
	if s == nil {
		return ErrSpecRequired
	}
	if !s.GetIsolationFloor().Valid() {
		return ErrIsolationFloorUnknown
	}
	if s.GetMilliCpu() == 0 || s.GetMemoryBytes() == 0 {
		return errors.New("sandbox: milli_cpu and memory_bytes must be greater than zero")
	}
	if len(s.GetEntrypoint()) == 0 || strings.TrimSpace(s.GetEntrypoint()[0]) == "" {
		return errors.New("sandbox: entrypoint is required")
	}

	// Validate working directory, mounts, and network allowlist settings.
	if wd := s.GetWorkdir(); wd != "" && !strings.HasPrefix(wd, "/") {
		return errors.Errorf("sandbox: workdir must be absolute: %q", wd)
	}
	for _, m := range s.GetMounts() {
		if !strings.HasPrefix(m.GetTarget(), "/") {
			return errors.Errorf("sandbox: mount target must be absolute: %q", m.GetTarget())
		}
		kind := m.GetKind()
		if kind != MountKind_MOUNT_KIND_TMPFS && strings.TrimSpace(m.GetSource()) == "" {
			return errors.Errorf("sandbox: mount source is required for target %q", m.GetTarget())
		}
	}
	mode := s.EffectiveNetworkMode()
	if mode == NetworkMode_NETWORK_MODE_ALLOWLIST && len(s.GetNetworkAllowlist()) == 0 {
		return errors.New("sandbox: network_allowlist is required for NETWORK_MODE_ALLOWLIST")
	}

	// Validate requested graphics cards and attachments.
	if err := s.GetCapabilities().GetGpuCards().Validate(); err != nil {
		return errors.Wrap(err, "sandbox: gpu_cards")
	}
	for _, att := range s.GetAttachments() {
		if att.GetKind() == AttachmentKind_ATTACHMENT_KIND_UNKNOWN {
			return errors.New("sandbox: attachment kind is required")
		}
	}
	return nil
}

// ValidateBackendCapabilities verifies that caps satisfies every isolation,
// network, and hardware requirement of spec, failing closed without downgrade.
func ValidateBackendCapabilities(spec *SandboxSpec, caps *BackendCapabilities) error {
	// Validate inputs and enforce the ordered isolation floor strictly.
	if err := spec.Validate(); err != nil {
		return err
	}
	if caps == nil {
		return ErrBackendUnavailable
	}
	if !caps.GetIsolationFloor().Meets(spec.GetIsolationFloor()) {
		return errors.Wrapf(
			ErrIsolationFloorUnmet,
			"backend %q offers %s, spec requires %s",
			caps.GetBackendId(),
			caps.GetIsolationFloor().String(),
			spec.GetIsolationFloor().String(),
		)
	}

	// Require the backend to enforce the requested network isolation mode.
	mode := spec.EffectiveNetworkMode()
	if !slices.Contains(caps.GetSupportedNetworkModes(), mode) {
		return errors.Wrapf(
			ErrNetworkModeUnsupported,
			"backend %q does not support %s",
			caps.GetBackendId(),
			mode.String(),
		)
	}

	// Verify optional hardware capabilities required by the spec.
	reqCaps := spec.GetCapabilities()
	if reqCaps.GetGuiWayland() && !caps.GetSupportsGuiWayland() {
		return errors.Wrapf(ErrCapabilitiesUnmet, "backend %q does not support gui_wayland", caps.GetBackendId())
	}
	if reqCaps.GetSnapshotRestore() && !caps.GetSupportsSnapshotRestore() {
		return errors.Wrapf(ErrCapabilitiesUnmet, "backend %q does not support snapshot_restore", caps.GetBackendId())
	}
	if reqCaps.GetKvmNested() && !caps.GetSupportsKvmNested() {
		return errors.Wrapf(ErrCapabilitiesUnmet, "backend %q does not support kvm_nested", caps.GetBackendId())
	}
	return nil
}
