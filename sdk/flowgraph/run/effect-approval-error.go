package flowgraph_run

import (
	"strings"

	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// EffectApprovalRequiredError is returned by ResumeRunWithOptions when one or
// more effectful Steps would rerun without an explicit per-Step decision.
type EffectApprovalRequiredError struct {
	// Steps lists the unapproved effectful Steps in sorted node ID order.
	Steps []*s4wave_flowgraph.FlowgraphResumeStepPreview
}

// Error names every effectful Step that requires explicit approval before
// resuming, noting unknown receipts as possibly already done.
func (e *EffectApprovalRequiredError) Error() string {
	// Format each unapproved Step with its receipt status and optional summary.
	parts := make([]string, 0, len(e.Steps))
	for _, step := range e.Steps {
		desc := step.GetNodeId()
		if step.GetReceipt() == s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
			desc += " (unknown receipt, possibly already done)"
		}
		if summary := strings.TrimSpace(step.GetEffect().GetSummary()); summary != "" {
			desc += ": " + summary
		}
		parts = append(parts, desc)
	}
	return "resume requires explicit per-step approval for effectful steps: " + strings.Join(parts, "; ")
}

// NodeIDs returns the sorted node IDs of the unapproved effectful Steps.
func (e *EffectApprovalRequiredError) NodeIDs() []string {
	ids := make([]string, 0, len(e.Steps))
	for _, step := range e.Steps {
		ids = append(ids, step.GetNodeId())
	}
	return ids
}

// _ is a type assertion.
var _ error = (*EffectApprovalRequiredError)(nil)
