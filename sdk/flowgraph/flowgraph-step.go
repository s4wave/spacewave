package s4wave_flowgraph

// llmTransformConfigID is the Forge exec controller ID for stateless model
// transform Steps, matched here without importing sdk/flowgraph/llm.
const llmTransformConfigID = "space-exec/llm-transform"

// EffectiveEffect returns the normalized side-effect declaration of s,
// combining any explicit FlowgraphEffect with implicit model or spend
// declarations from the Step's Target and Bound. It returns nil for a pure
// Step.
func (s *FlowgraphStep) EffectiveEffect() *FlowgraphEffect {
	// Return nil when the Step has no explicit or implicit side effects.
	if s == nil {
		return nil
	}
	explicit := s.GetEffect()
	hasModel := s.GetTarget().GetExec().GetController().GetId() == llmTransformConfigID
	hasSpend := s.GetBound().GetMaxSpend() > 0 || stepDeclaresSpendOutput(s)
	if explicit == nil && !hasModel && !hasSpend {
		return nil
	}

	// Merge declared and inferred kinds in canonical enum order without duplicates.
	var kinds [4]bool
	for _, kind := range explicit.GetKinds() {
		if kind > FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_UNKNOWN && int(kind) < len(kinds) {
			kinds[kind] = true
		}
	}
	if explicit != nil && len(explicit.GetKinds()) == 0 && !hasModel && !hasSpend {
		kinds[FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL] = true
	}
	if hasModel {
		kinds[FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_MODEL] = true
	}
	if hasSpend {
		kinds[FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_SPEND] = true
	}

	// Build the normalized FlowgraphEffect with the explicit summary preserved.
	out := &FlowgraphEffect{Summary: explicit.GetSummary()}
	for _, kind := range []FlowgraphEffectKind{
		FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_MODEL,
		FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_SPEND,
		FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL,
	} {
		if kinds[kind] {
			out.Kinds = append(out.Kinds, kind)
		}
	}
	return out
}

// IsEffectful reports whether s calls a model, spends money, or acts outside
// the Space.
func (s *FlowgraphStep) IsEffectful() bool {
	return s.EffectiveEffect() != nil
}

// IsCapture reports whether s takes a time-stamped capture from a source.
func (s *FlowgraphStep) IsCapture() bool {
	cap := s.GetCapture()
	return cap.GetSource() != "" || cap.GetSummary() != ""
}

// IsActive reports whether p records an active owner-requested pause.
func (p *FlowgraphRunPause) IsActive() bool {
	return p.GetMode() != FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_UNSPECIFIED
}

// IsRecorded reports whether r holds a recorded capture provenance entry.
func (r *FlowgraphCaptureRecord) IsRecorded() bool {
	return r.GetTaskKey() != "" || r.GetSource() != "" || r.GetOutputPort() != ""
}

// stepDeclaresSpendOutput reports whether s's Forge Target declares the
// reserved spend output port.
func stepDeclaresSpendOutput(s *FlowgraphStep) bool {
	for _, output := range s.GetTarget().GetOutputs() {
		if output.GetName() == SpendOutputName {
			return true
		}
	}
	return false
}
