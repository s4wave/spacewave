// Package forge_sandbox defines the unified SandboxSpec contract, ordered
// isolation floor validation, DevicePolicy consent gate, and the pluggable
// SandboxRuntime backend interface shared by Forge, Spacewave, and GLaDOS.
package forge_sandbox

import (
	"context"

	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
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
)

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
