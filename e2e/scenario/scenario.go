package scenario

import (
	"context"

	"github.com/s4wave/spacewave/e2e/runtime"
)

// Scenario is one user flow with stable tags for CI slicing.
type Scenario struct {
	// Name identifies the scenario.
	Name string
	// Tags lists stable selector tags for CI slicing.
	Tags []string
	// Session declares the session boundary required before running.
	Session runtime.SessionRequirement
	// Run executes the scenario against the supplied runtime.
	Run func(context.Context, runtime.Runtime) error
}
