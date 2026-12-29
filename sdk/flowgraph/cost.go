package s4wave_flowgraph

import (
	"fmt"
)

// NodeCostKind classifies whether a node costs compute time, money/spend, or
// performs an external action outside the Space.
type NodeCostKind string

const (
	// NodeCostKindTime marks compute, remote transfer, or long-running work.
	NodeCostKindTime NodeCostKind = "time"
	// NodeCostKindMoney marks metered spend or paid model invocations.
	NodeCostKindMoney NodeCostKind = "money"
	// NodeCostKindExternal marks side effects outside pure Space state.
	NodeCostKindExternal NodeCostKind = "external"
)

// NodeCostItem describes one concrete time, money, or external cost driver on a node.
type NodeCostItem struct {
	// Kind classifies the cost as time, money, or external.
	Kind NodeCostKind `json:"kind"`
	// Label is a short badge-friendly label.
	Label string `json:"label"`
	// Detail explains the specific bound, model, hardware, or side effect.
	Detail string `json:"detail"`
}

// NodeCostSummary summarizes upfront what a Flowgraph node costs in time, money,
// or external side effects before a person executes it.
type NodeCostSummary struct {
	// CostsTime is true when running the node consumes measurable compute or remote time.
	CostsTime bool `json:"costsTime"`
	// CostsMoney is true when running the node can incur metered spend or paid API calls.
	CostsMoney bool `json:"costsMoney"`
	// HasExternalEffect is true when the node acts outside pure Space computation.
	HasExternalEffect bool `json:"hasExternalEffect"`
	// Items lists every concrete cost driver in deterministic order.
	Items []NodeCostItem `json:"items,omitempty"`
}

// DescribeNodeCost inspects a FlowgraphNode's Step effects, bounds, subgraph,
// and hardware requirements to report what costs time or money before running.
func DescribeNodeCost(node *FlowgraphNode) NodeCostSummary {
	// Inspect Step effects, spend bounds, and nested subgraph execution.
	var summary NodeCostSummary
	if node == nil {
		return summary
	}
	if step := node.GetStep(); step != nil {
		if eff := step.EffectiveEffect(); eff != nil {
			for _, kind := range eff.GetKinds() {
				switch kind {
				case FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_MODEL:
					summary.CostsMoney = true
					summary.CostsTime = true
					summary.Items = append(summary.Items, NodeCostItem{
						Kind:   NodeCostKindMoney,
						Label:  "Model call",
						Detail: effectDetail(eff.GetSummary(), "Calls an AI model, which costs time and metered quota"),
					})
				case FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_SPEND:
					summary.CostsMoney = true
					detail := "Incurs metered spend"
					if maxSpend := step.GetBound().GetMaxSpend(); maxSpend > 0 {
						detail = fmt.Sprintf("Metered spend capped at %d", maxSpend)
					}
					summary.Items = append(summary.Items, NodeCostItem{
						Kind:   NodeCostKindMoney,
						Label:  "Metered spend",
						Detail: effectDetail(eff.GetSummary(), detail),
					})
				case FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL:
					summary.HasExternalEffect = true
					summary.CostsTime = true
					summary.Items = append(summary.Items, NodeCostItem{
						Kind:   NodeCostKindExternal,
						Label:  "External action",
						Detail: effectDetail(eff.GetSummary(), "Acts outside the Space and cannot be undone by rollback"),
					})
				}
			}
		}
		if step.GetCompositeFlowgraphKey() != "" {
			summary.CostsTime = true
			summary.Items = append(summary.Items, NodeCostItem{
				Kind:   NodeCostKindTime,
				Label:  "Nested subgraph",
				Detail: "Runs child Flowgraph " + step.GetCompositeFlowgraphKey(),
			})
		}
		if step.GetTarget().GetExec().GetController().GetId() != "" && !summary.CostsTime {
			summary.CostsTime = true
			summary.Items = append(summary.Items, NodeCostItem{
				Kind:   NodeCostKindTime,
				Label:  "Worker task",
				Detail: "Executes on a Forge Worker (" + step.GetTarget().GetExec().GetController().GetId() + ")",
			})
		}
	}

	// Inspect hardware and replica reservations on standing nodes.
	if req := node.GetRequirements(); req != nil {
		if req.GetCards().GetCount() > 0 {
			summary.CostsTime = true
			summary.CostsMoney = true
			summary.Items = append(summary.Items, NodeCostItem{
				Kind:   NodeCostKindMoney,
				Label:  "GPU reservation",
				Detail: fmt.Sprintf("Reserves %d GPU card(s)", req.GetCards().GetCount()),
			})
		}
		if req.GetMilliCpu() > 0 || req.GetMemoryBytes() > 0 {
			summary.CostsTime = true
			summary.Items = append(summary.Items, NodeCostItem{
				Kind:   NodeCostKindTime,
				Label:  "Compute reservation",
				Detail: fmt.Sprintf("Reserves %d milli-CPU and %d bytes memory", req.GetMilliCpu(), req.GetMemoryBytes()),
			})
		}
		if req.GetReplicas() > 1 {
			summary.CostsTime = true
			summary.Items = append(summary.Items, NodeCostItem{
				Kind:   NodeCostKindTime,
				Label:  "Multiple replicas",
				Detail: fmt.Sprintf("Runs %d copies across distinct Devices", req.GetReplicas()),
			})
		}
	}
	return summary
}

// effectDetail returns summary when nonempty, otherwise fallback.
func effectDetail(summary, fallback string) string {
	if summary != "" {
		return summary
	}
	return fallback
}
