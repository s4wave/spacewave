package forge_sandbox

import (
	"context"

	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
)

// StartResult returns the live runtime identity and completion waiter for one
// started sandbox instance.
type StartResult struct {
	// Identity is the durable runtime identity persisted in the Reservation.
	Identity *forge_runtime.BackendRuntimeIdentity
	// Wait blocks until the sandbox workload exits or ctx is canceled, returning
	// its exit code and combined output if not streamed.
	Wait func(ctx context.Context) (exitCode int, output string, err error)
}
