package forge_lib_sandbox

import (
	"context"

	"github.com/s4wave/spacewave/db/unixfs"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
)

// Admission reserves Worker capacity from Forge's single runtime ledger before
// a sandbox backend starts.
type Admission interface {
	// Reserve debits Worker capacity for executionKey on backendID using spec's
	// CPU, memory, and GPU card requirements.
	Reserve(
		ctx context.Context,
		executionKey string,
		backendID string,
		spec *forge_sandbox.SandboxSpec,
		waiting Waiting,
	) (Reservation, error)
}

// CursorResolver is implemented by an Admission whose Worker can read the Space
// UnixFS objects a SandboxSpec names as its root and mounts.
type CursorResolver interface {
	// ResolveCursors opens spec's UnixFS root, nil when it has none, and its
	// UnixFS mounts by target. release must run after the runtime has stopped.
	ResolveCursors(ctx context.Context, spec *forge_sandbox.SandboxSpec) (
		root unixfs.FSCursor,
		mounts map[string]unixfs.FSCursor,
		release func(),
		err error,
	)
}

// Waiting reports what blocks a Reserve, or nil once nothing does, matching
// forge_target.ExecControllerHandle.SetWaiting.
type Waiting func(ctx context.Context, waiting *forge_target.Waiting) error

// Reservation fences one sandbox runtime instance against Worker drain and
// releases its capacity only after CleanupReceipt confirms RuntimeStopped.
type Reservation interface {
	// ReservationObjectKey returns the durable Forge Reservation object key.
	ReservationObjectKey() string
	// Generation returns the fenced reservation generation.
	Generation() uint64
	// Devices returns the host device nodes of the graphics cards this grant
	// holds.
	Devices() []string
	// Launch records runtime custody under the Worker's launch fence and runs
	// start to launch the backend. A drain returns
	// forge_runtime.ErrCapacityDraining.
	Launch(ctx context.Context, start func(runtimeID string) (*forge_runtime.BackendRuntimeIdentity, error)) error
	// Release stops the runtime through Forge's RuntimeStopper (confirming
	// CleanupReceipt.RuntimeStopped) and credits capacity exactly once.
	Release(ctx context.Context) (*forge_runtime.CleanupReceipt, error)
}
