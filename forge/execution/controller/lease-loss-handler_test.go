package execution_controller

import (
	"context"
	"sync/atomic"

	space_exec "github.com/s4wave/spacewave/core/forge/exec"
)

// leaseLossHandler runs one attempt of a target and reports which run it is.
type leaseLossHandler struct {
	// runs counts target starts across reclaimed claims.
	runs *atomic.Int32
	// started signals the first target start.
	started chan struct{}
	// drained signals the first target's return.
	drained chan struct{}
	// first is the first run's behavior. Later runs succeed at once.
	first func(context.Context) error
}

// Execute runs the first attempt's behavior, or succeeds on a later run.
func (h *leaseLossHandler) Execute(ctx context.Context) error {
	// Succeed at once when an earlier run already used the first behavior.
	if h.runs.Add(1) != 1 {
		return nil
	}

	// Bracket the first run with its start and drain signals.
	close(h.started)
	defer close(h.drained)
	return h.first(ctx)
}

// _ is a type assertion.
var _ space_exec.Handler = (*leaseLossHandler)(nil)
