package s4wave_flowgraph

// RerunNodeIDs returns the sorted node IDs of Steps that would rerun.
func (p *PreviewFlowgraphRunResumeResponse) RerunNodeIDs() []string {
	return p.nodeIDsWithAction(FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_RERUN)
}

// ReusedNodeIDs returns the sorted node IDs of Steps whose prior outputs are
// reused without rerunning.
func (p *PreviewFlowgraphRunResumeResponse) ReusedNodeIDs() []string {
	return p.nodeIDsWithAction(FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_REUSED)
}

// DroppedNodeIDs returns the sorted node IDs of Steps dropped by the target
// graph revision.
func (p *PreviewFlowgraphRunResumeResponse) DroppedNodeIDs() []string {
	return p.nodeIDsWithAction(FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_DROPPED)
}

// HeldNodeIDs returns the sorted node IDs of Steps that have waiting inputs
// but stay held under these resume choices.
func (p *PreviewFlowgraphRunResumeResponse) HeldNodeIDs() []string {
	return p.nodeIDsWithAction(FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD)
}

// StaleNodeIDs returns the sorted node IDs of dependent Steps marked stale by
// a new capture choice.
func (p *PreviewFlowgraphRunResumeResponse) StaleNodeIDs() []string {
	var ids []string
	for _, step := range p.GetSteps() {
		if step.GetStale() {
			ids = append(ids, step.GetNodeId())
		}
	}
	return ids
}

// ReplacedNodeIDs returns the sorted node IDs of Steps whose definition changed
// between the run's pinned revision and the target revision.
func (p *PreviewFlowgraphRunResumeResponse) ReplacedNodeIDs() []string {
	var ids []string
	for _, step := range p.GetSteps() {
		if step.GetReplaced() {
			ids = append(ids, step.GetNodeId())
		}
	}
	return ids
}

// SemanticsChangedNodeIDs returns the sorted node IDs of replaced Steps whose
// external effect, acknowledgment, or idempotency contract changed.
func (p *PreviewFlowgraphRunResumeResponse) SemanticsChangedNodeIDs() []string {
	var ids []string
	for _, step := range p.GetSteps() {
		if step.GetSemanticsChanged() {
			ids = append(ids, step.GetNodeId())
		}
	}
	return ids
}

// UnapprovedEffectNodeIDs returns the sorted node IDs of effectful Steps that
// would rerun and still require explicit per-Step approval.
func (p *PreviewFlowgraphRunResumeResponse) UnapprovedEffectNodeIDs() []string {
	var ids []string
	for _, step := range p.GetSteps() {
		if step.GetNeedsEffectApproval() {
			ids = append(ids, step.GetNodeId())
		}
	}
	return ids
}

// nodeIDsWithAction collects the node IDs matching action in response order.
func (p *PreviewFlowgraphRunResumeResponse) nodeIDsWithAction(action FlowgraphResumeStepAction) []string {
	var ids []string
	for _, step := range p.GetSteps() {
		if step.GetAction() == action {
			ids = append(ids, step.GetNodeId())
		}
	}
	return ids
}
