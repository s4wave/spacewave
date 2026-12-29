package s4wave_flowgraph

import (
	"context"
	"strings"

	"github.com/s4wave/spacewave/db/world"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// ActionDecision reports whether one action is permitted on a traced node, or
// why it is denied with an HTTP-aligned status code (403 forbidden, 503 unavailable).
type ActionDecision struct {
	// Action identifies the operation (such as "inspect", "edit", "open-port", "read-logs").
	Action string `json:"action"`
	// Allowed is true when the action is permitted and currently available.
	Allowed bool `json:"allowed"`
	// DeniedCode is 403 for authorization refusal, 503 for unavailable/offline
	// runtime targets, or 0 when Allowed is true.
	DeniedCode int `json:"deniedCode,omitempty"`
	// DeniedReason explains why the action is refused or unavailable.
	DeniedReason string `json:"deniedReason,omitempty"`
}

// MissingLink names the first broken link in a node's readiness chain and the
// concrete component responsible for supplying it.
type MissingLink struct {
	// Stage identifies the failing link stage (binding, object-type, node-type,
	// placement, device, worker, policy, transport, or permission).
	Stage string `json:"stage"`
	// Source names the component or object that must supply the missing link.
	Source string `json:"source"`
	// Detail states the exact unmet requirement or failure reason.
	Detail string `json:"detail"`
}

// TraceCopy describes one placed Device copy of a traced node.
type TraceCopy struct {
	// DeviceKey is the Device object key.
	DeviceKey string `json:"deviceKey"`
	// State is the reported Device capability state string.
	State string `json:"state"`
	// Detail is the Device-reported status detail.
	Detail string `json:"detail,omitempty"`
	// Online is true when the Device is reachable and unrevoked.
	Online bool `json:"online"`
}

// FlowgraphNodeTrace is the canonical trace representation shared by CLI, TUI,
// web, and TypeScript SDK code-mode callers.
type FlowgraphNodeTrace struct {
	// ObjectKey is the bound or starting World object key, if any.
	ObjectKey string `json:"objectKey,omitempty"`
	// FlowgraphKey is the Flowgraph holding the node.
	FlowgraphKey string `json:"flowgraphKey"`
	// FlowgraphName is the display name of the Flowgraph.
	FlowgraphName string `json:"flowgraphName,omitempty"`
	// NodeID is the graph-local ID of the traced node.
	NodeID string `json:"nodeId"`
	// NodeType is the node's type_id.
	NodeType string `json:"nodeType"`
	// Revision is the observed Flowgraph object revision.
	Revision uint64 `json:"revision"`
	// State summarizes readiness (running, waiting, degraded, offline, draft, unbound).
	State string `json:"state"`
	// Ownership records who owns the node and which surface edits it.
	Ownership NodeOwnership `json:"ownership"`
	// UnmetRequirements lists each unmet scheduling or placement requirement.
	UnmetRequirements []string `json:"unmetRequirements,omitempty"`
	// Copies lists each placed Device copy and its observed status.
	Copies []TraceCopy `json:"copies,omitempty"`
	// Evidence records durable facts observed during the trace.
	Evidence []string `json:"evidence,omitempty"`
	// FirstMissingLink identifies the first unmet link at its source, or nil when ready.
	FirstMissingLink *MissingLink `json:"firstMissingLink,omitempty"`
	// Actions lists available and denied actions with 403/503 status codes.
	Actions []ActionDecision `json:"actions"`
}

// TraceOptions configures caller authority and reachability checks for tracing.
type TraceOptions struct {
	// CanEdit reports whether the caller has write permission on the Flowgraph.
	CanEdit bool
	// CanReadLogs reports whether the caller is authorized to read node logs or
	// open stream ports.
	CanReadLogs bool
	// DeviceOnline optionally reports whether a Device key is currently online.
	// When nil, an active non-revoked copy is treated as online.
	DeviceOnline func(deviceKey string) bool
}

// TraceFlowgraphNode produces a canonical FlowgraphNodeTrace from a snapshot
// without mutating World state or starting work.
func TraceFlowgraphNode(
	graphKey string,
	snapshot *FlowgraphSnapshot,
	nodeID string,
	opts TraceOptions,
) (*FlowgraphNodeTrace, bool) {
	// Locate the node in the observed snapshot.
	state := snapshot.GetState()
	node := state.GetNodes()[nodeID]
	if node == nil {
		return nil, false
	}
	ownership := ClassifyNodeOwnership(nodeID, node)
	binding := snapshot.GetBindings()[nodeID]
	draft := snapshot.GetDrafts()[nodeID]
	pstatus := snapshot.GetPlacementStatuses()[nodeID]
	placements := snapshot.GetPlacements()[nodeID]

	// Collect durable evidence lines and copy states.
	trace := &FlowgraphNodeTrace{
		ObjectKey:     node.GetObjectKey(),
		FlowgraphKey:  graphKey,
		FlowgraphName: state.GetName(),
		NodeID:        nodeID,
		NodeType:      node.GetTypeId(),
		Revision:      snapshot.GetRevision(),
		Ownership:     ownership,
	}
	trace.Evidence = append(trace.Evidence, "flowgraph "+graphKey+" rev "+uint64String(snapshot.GetRevision()))
	if binding != nil {
		trace.Evidence = append(trace.Evidence, "binding "+binding.GetObjectKey()+" ("+binding.GetState().String()+")")
	}
	anyActive, anyOnline := false, false
	for _, copyPlacement := range placements.GetCopies() {
		if copyPlacement.GetKind() != FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE {
			continue
		}
		devKey := copyPlacement.GetObjectKey()
		capState := s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_UNKNOWN
		detail := ""
		for _, cs := range pstatus.GetCopies() {
			if cs.GetDeviceKey() == devKey {
				capState = cs.GetState()
				detail = cs.GetDetail()
				break
			}
		}
		online := capState == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE
		if opts.DeviceOnline != nil {
			online = opts.DeviceOnline(devKey)
		}
		if capState == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE {
			anyActive = true
		}
		if online {
			anyOnline = true
		}
		trace.Copies = append(trace.Copies, TraceCopy{
			DeviceKey: devKey,
			State:     formatCopyStateName(capState),
			Detail:    detail,
			Online:    online,
		})
		trace.Evidence = append(trace.Evidence, "placement "+devKey+" ("+formatCopyStateName(capState)+")")
	}

	// Derive unmet requirements and the first missing link at its exact source.
	if waiting := pstatus.GetWaiting(); waiting != "" {
		trace.UnmetRequirements = append(trace.UnmetRequirements, waiting)
		trace.Evidence = append(trace.Evidence, "waiting: "+waiting)
	}
	trace.FirstMissingLink, trace.State = classifyFirstMissingLink(node, binding, draft, pstatus, trace.Copies, anyActive, anyOnline)

	// Compute consistent permitted and denied actions (403 vs 503).
	trace.Actions = buildTraceActions(ownership, trace.Copies, anyActive, anyOnline, opts)
	return trace, true
}

// TraceObject resolves an authorized World object key to its Flowgraph node
// traces. Restricted graphs are omitted without leaking existence or count.
func TraceObject(ctx context.Context, ws world.WorldState, objectKey string, opts TraceOptions) ([]*FlowgraphNodeTrace, error) {
	// Find all authorized Flowgraph nodes referencing objectKey.
	details, err := ReadObjectUseDetails(ctx, ws, objectKey)
	if err != nil {
		return nil, err
	}
	var traces []*FlowgraphNodeTrace
	for _, detail := range details {
		snap, err := ReadFlowgraph(ctx, ws, detail.FlowgraphKey)
		if err != nil {
			if isRestrictedOrMissing(ctx, err) {
				continue
			}
			return nil, err
		}
		snap.Bindings, err = ReadBindings(ctx, ws, nil, "", snap.GetState())
		if err != nil {
			return nil, err
		}
		for _, binding := range snap.GetBindings() {
			if binding.GetState() == FlowgraphBindingState_FLOWGRAPH_BINDING_STATE_UNREGISTERED {
				binding.State = FlowgraphBindingState_FLOWGRAPH_BINDING_STATE_BOUND
				binding.Detail = ""
			}
		}
		snap.PlacementStatuses, err = ReadPlacementStatuses(ctx, ws, detail.FlowgraphKey, snap)
		if err != nil {
			return nil, err
		}
		if tr, ok := TraceFlowgraphNode(detail.FlowgraphKey, snap, detail.NodeID, opts); ok {
			if tr.ObjectKey == "" {
				tr.ObjectKey = objectKey
			}
			traces = append(traces, tr)
		}
	}
	return traces, nil
}

// classifyFirstMissingLink walks the readiness chain in causal order and names
// the first unmet link and the source responsible for supplying it.
func classifyFirstMissingLink(
	node *FlowgraphNode,
	binding *FlowgraphBinding,
	draft string,
	pstatus *FlowgraphPlacementStatus,
	copies []TraceCopy,
	anyActive, anyOnline bool,
) (*MissingLink, string) {
	// Check draft node-type availability first.
	if draft != "" {
		return &MissingLink{
			Stage:  "node-type",
			Source: "plugin-registry:" + node.GetTypeId(),
			Detail: draft,
		}, "draft"
	}

	// Check object binding availability and ObjectType registration next.
	if binding != nil {
		switch binding.GetState() {
		case FlowgraphBindingState_FLOWGRAPH_BINDING_STATE_UNAVAILABLE:
			return &MissingLink{
				Stage:  "binding",
				Source: "world:" + binding.GetObjectKey(),
				Detail: "bound object " + binding.GetObjectKey() + " is not present in the Space",
			}, "unbound"
		case FlowgraphBindingState_FLOWGRAPH_BINDING_STATE_UNREGISTERED:
			return &MissingLink{
				Stage:  "object-type",
				Source: "objecttype-registry:" + binding.GetTypeId(),
				Detail: binding.GetDetail(),
			}, "unbound"
		}
	}

	// Check unmet scheduling/placement requirements on waiting standing nodes.
	if waiting := pstatus.GetWaiting(); waiting != "" {
		return classifyWaitingMissingLink(node, waiting), "waiting"
	}

	// Check placed copies for missing, rejected, or offline Devices.
	if len(copies) == 0 && node.GetStep() == nil {
		return &MissingLink{
			Stage:  "placement",
			Source: "scheduler",
			Detail: "node is not placed on any Device",
		}, "waiting"
	}
	for _, cp := range copies {
		if cp.State == "rejected" {
			return &MissingLink{
				Stage:  "policy",
				Source: cp.DeviceKey,
				Detail: cp.Detail,
			}, "degraded"
		}
		if !cp.Online && len(copies) > 0 && !anyOnline {
			return &MissingLink{
				Stage:  "transport",
				Source: cp.DeviceKey,
				Detail: "placed Device " + cp.DeviceKey + " is offline",
			}, "offline"
		}
	}
	if len(copies) > 0 && !anyActive {
		first := copies[0]
		return &MissingLink{
			Stage:  "device",
			Source: first.DeviceKey,
			Detail: first.Detail,
		}, "waiting"
	}
	return nil, "running"
}

// classifyWaitingMissingLink maps waitingReason text to its concrete missing link source.
func classifyWaitingMissingLink(node *FlowgraphNode, waiting string) *MissingLink {
	lower := strings.ToLower(waiting)
	switch {
	case strings.Contains(lower, "device policy"):
		return &MissingLink{
			Stage:  "policy",
			Source: "device-policy:" + node.GetTypeId(),
			Detail: waiting,
		}
	case strings.Contains(lower, "no running forge worker"):
		return &MissingLink{
			Stage:  "worker",
			Source: "forge-worker",
			Detail: waiting,
		}
	case strings.Contains(lower, "cannot take it"):
		return &MissingLink{
			Stage:  "worker",
			Source: "forge-capacity",
			Detail: waiting,
		}
	case strings.Contains(lower, "no device") || strings.Contains(lower, "no free device"):
		return &MissingLink{
			Stage:  "device",
			Source: "space-devices",
			Detail: waiting,
		}
	default:
		return &MissingLink{
			Stage:  "placement",
			Source: "scheduler",
			Detail: waiting,
		}
	}
}

// buildTraceActions derives consistent permitted and denied actions (403/503).
func buildTraceActions(
	ownership NodeOwnership,
	copies []TraceCopy,
	anyActive, anyOnline bool,
	opts TraceOptions,
) []ActionDecision {
	// Inspect is allowed because the caller already read the graph snapshot.
	actions := []ActionDecision{{Action: "inspect", Allowed: true}}

	// Edit requires write permission and must route through the owning surface.
	switch {
	case !opts.CanEdit:
		actions = append(actions, ActionDecision{
			Action:       "edit",
			Allowed:      false,
			DeniedCode:   403,
			DeniedReason: "caller lacks write permission on this Flowgraph",
		})
	case ownership.Managed:
		actions = append(actions, ActionDecision{
			Action:       "edit",
			Allowed:      false,
			DeniedCode:   403,
			DeniedReason: "managed by " + ownership.Owner + "; route changes through " + ownership.EditableVia,
		})
	default:
		actions = append(actions, ActionDecision{Action: "edit", Allowed: true})
	}

	// Opening ports and reading logs require both permission (403) and an online placed copy (503).
	for _, actionName := range []string{"open-port", "read-logs"} {
		switch {
		case !opts.CanReadLogs:
			actions = append(actions, ActionDecision{
				Action:       actionName,
				Allowed:      false,
				DeniedCode:   403,
				DeniedReason: "caller is not authorized to access node streams or logs",
			})
		case len(copies) == 0:
			actions = append(actions, ActionDecision{
				Action:       actionName,
				Allowed:      false,
				DeniedCode:   503,
				DeniedReason: "node is not placed on any Device",
			})
		case !anyOnline:
			actions = append(actions, ActionDecision{
				Action:       actionName,
				Allowed:      false,
				DeniedCode:   503,
				DeniedReason: "placed Device is offline",
			})
		case !anyActive:
			actions = append(actions, ActionDecision{
				Action:       actionName,
				Allowed:      false,
				DeniedCode:   503,
				DeniedReason: "node is not active on its placed Device",
			})
		default:
			actions = append(actions, ActionDecision{Action: actionName, Allowed: true})
		}
	}
	return actions
}

// formatCopyStateName formats a DeviceCapabilityState into a lowercase status name.
func formatCopyStateName(state s4wave_device.DeviceCapabilityState) string {
	switch state {
	case s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE:
		return "active"
	case s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE:
		return "available"
	case s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_DECLARED:
		return "declared"
	case s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_DISABLED:
		return "disabled"
	case s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_GRANT_BLOCKED:
		return "grant-blocked"
	case s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED:
		return "rejected"
	default:
		return "unknown"
	}
}

// uint64String formats a uint64 in base 10 without importing strconv.
func uint64String(v uint64) string {
	// Convert v to decimal digits from right to left into a stack buffer.
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
