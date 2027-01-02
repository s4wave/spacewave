//go:build !js

package flowgraph_llm_test

import (
	"context"

	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// captureExecHandle wraps an access handle and records outputs published by SetOutputs.
type captureExecHandle struct {
	// ExecControllerHandle supplies storage access.
	forge_target.ExecControllerHandle
	// outputs stores the latest ValueSlice written via SetOutputs.
	outputs forge_value.ValueSlice
}

// SetOutputs records the published output slice for test inspection.
func (h *captureExecHandle) SetOutputs(_ context.Context, outps forge_value.ValueSlice, _ bool) error {
	h.outputs = append(forge_value.ValueSlice(nil), outps...)
	return nil
}

// _ is a type assertion.
var _ forge_target.ExecControllerHandle = (*captureExecHandle)(nil)
