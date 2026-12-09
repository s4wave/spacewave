package forge_sandbox

import "github.com/pkg/errors"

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
