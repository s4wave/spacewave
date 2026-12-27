package execution_controller

import (
	"context"

	space_exec "github.com/s4wave/spacewave/core/forge/exec"
)

// blockingHandler is a target that runs until its Execution is interrupted.
type blockingHandler struct{}

// Execute waits for the interruption.
func (blockingHandler) Execute(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// _ is a type assertion.
var _ space_exec.Handler = blockingHandler{}
