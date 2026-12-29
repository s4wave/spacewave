// Package forge_sandbox defines the unified SandboxSpec contract, ordered
// isolation floor validation, DevicePolicy consent gate, and the pluggable
// SandboxRuntime backend interface shared by Forge, Spacewave, and GLaDOS.
package forge_sandbox

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
)

var (
	// ErrSpecRequired is returned when a SandboxSpec is nil.
	ErrSpecRequired = errors.New("sandbox: spec is required")
	// ErrIsolationFloorUnknown is returned when a spec leaves isolation_floor unset.
	ErrIsolationFloorUnknown = errors.New("sandbox: isolation floor is required")
	// ErrIsolationFloorUnmet is returned when no available backend satisfies
	// the requested isolation floor. Admission fails closed and never downgrades.
	ErrIsolationFloorUnmet = errors.New("sandbox: requested isolation floor is not met")
	// ErrBackendNotFound is returned when a pinned backend is not registered.
	ErrBackendNotFound = errors.New("sandbox: backend not registered")
	// ErrBackendUnavailable is returned when a backend's host prerequisites are
	// absent, such as missing /dev/s4fs or bwrap.
	ErrBackendUnavailable = errors.New("sandbox: backend unavailable on host")
	// ErrNetworkModeUnsupported is returned when a backend cannot enforce the
	// requested NetworkMode.
	ErrNetworkModeUnsupported = errors.New("sandbox: network mode unsupported")
	// ErrPolicyDenied is returned when local DevicePolicy refuses the Space or
	// backend.
	ErrPolicyDenied = errors.New("sandbox: denied by device policy")
	// ErrCapabilitiesUnmet is returned when a backend lacks a required hardware
	// or display capability.
	ErrCapabilitiesUnmet = errors.New("sandbox: required capabilities not met")
	// ErrUnsupportedOperation is returned when a backend does not implement an
	// optional lifecycle operation such as Snapshot or Attach.
	ErrUnsupportedOperation = errors.New("sandbox: operation unsupported by backend")
	// ErrAbiMismatch is returned when restoring a checkpoint whose backend ABI
	// version does not match the host backend.
	ErrAbiMismatch = errors.New("sandbox: checkpoint backend ABI mismatch")
	// ErrRuntimeNotFound is returned when stopping or attaching to an unknown
	// runtime identifier.
	ErrRuntimeNotFound = errors.New("sandbox: runtime instance not found")
)

const (
	// BackendBwrap is the canonical Forge backend identifier for Bubblewrap
	// process confinement.
	BackendBwrap = "bwrap"
	// BackendS4fsNs is the canonical Forge backend identifier for Linux s4fs
	// namespace containers.
	BackendS4fsNs = "s4fs-ns"
	// BackendDocker is the canonical Forge backend identifier for Docker
	// containers.
	BackendDocker = "docker"
	// BackendKvmQemu is the canonical Forge backend identifier for QEMU KVM
	// virtual machines.
	BackendKvmQemu = "kvm-qemu"
	// BackendWasmVm is the canonical Forge backend identifier for WebAssembly
	// virtual machines.
	BackendWasmVm = "wasm-vm"
	// CapabilityPluginBuildSandbox is advertised in WorkerCapacity.Backends when
	// a Worker runs an active s4fs-ns or kvm-qemu sandbox runtime that can
	// isolate non-block plugin builds and live Vite frontends.
	CapabilityPluginBuildSandbox = "plugin-build-sandbox"
)

// IsPluginBuildSandboxBackend reports whether backendID identifies a sandbox
// runtime backend that satisfies the non-block plugin build isolation floor.
func IsPluginBuildSandboxBackend(backendID string) bool {
	return backendID == BackendS4fsNs || backendID == BackendKvmQemu
}

// SupportsPluginBuildSandbox reports whether observed WorkerCapacity backends
// advertise the host-verified CapabilityPluginBuildSandbox capability token.
func SupportsPluginBuildSandbox(backends []string) bool {
	return slices.Contains(backends, CapabilityPluginBuildSandbox)
}

// DeclaresPluginBuildSandboxBackend reports whether a pre-observation Worker
// declaration lists a real s4fs-ns or kvm-qemu sandbox backend. It ignores
// CapabilityPluginBuildSandbox so declarations cannot spoof host readiness.
func DeclaresPluginBuildSandboxBackend(backends []string) bool {
	return slices.ContainsFunc(backends, IsPluginBuildSandboxBackend)
}

// HostChecker is implemented by backends whose host prerequisites, such as a
// kernel module, device node, privilege, or executable, can be missing while
// the backend stays registered. Registry.Select calls CheckHost after the
// capability and consent checks; it returns ErrBackendUnavailable when this
// host cannot run spec now, which lets another Worker in the Space claim it.
type HostChecker interface {
	// CheckHost reports whether this host can currently run spec.
	CheckHost(ctx context.Context, spec *SandboxSpec) error
}

// OrphanReaper is implemented by backends whose sandbox processes can outlive the
// daemon that started them.
type OrphanReaper interface {
	// ReapOrphans stops every sandbox whose daemon has died and returns their
	// names. It leaves the sandboxes of a live daemon alone.
	ReapOrphans(ctx context.Context) ([]string, error)
}

// AllStopper is implemented by backends that can stop everything they run.
type AllStopper interface {
	// StopAll stops every sandbox this process runs and confirms each exit.
	StopAll(ctx context.Context) error
}

// SandboxRuntime is the 7-method pluggable execution boundary implemented by
// each isolation backend (bwrap, s4fs-ns, docker, kvm-qemu, wasm-vm).
type SandboxRuntime interface {
	// Capabilities reports the isolation floor, hardware capabilities, network
	// modes, and checkpoint ABI version supported on the current host.
	Capabilities(ctx context.Context) (*BackendCapabilities, error)
	// Start launches one sandbox instance under the caller's fenced runtime ID
	// and returns its handle and persisted BackendRuntimeIdentity.
	Start(ctx context.Context, req *StartRequest) (*StartResult, error)
	// Stop terminates the identified sandbox instance, tears down mounts and
	// processes in order, and returns a CleanupReceipt confirming
	// RuntimeStopped before the caller releases its Forge Reservation.
	Stop(ctx context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error)
	// Attach opens a live terminal or virtual display stream on a running
	// sandbox instance.
	Attach(ctx context.Context, runtimeID string, attachment *Attachment) (*AttachSession, error)
	// Snapshot pauses guest writes and captures a content-addressed checkpoint
	// of the writable overlay and optional guest memory.
	Snapshot(ctx context.Context, runtimeID string) (*SnapshotResult, error)
	// Restore launches a sandbox from a previously captured checkpoint after
	// verifying backend ABI compatibility.
	Restore(ctx context.Context, req *RestoreRequest) (*StartResult, error)
	// Reconcile checks whether a previously persisted BackendRuntimeIdentity is
	// still live on this host after a Worker restart.
	Reconcile(ctx context.Context, identity *forge_runtime.BackendRuntimeIdentity) (*ReconcileResult, error)
}
