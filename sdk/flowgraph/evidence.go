package s4wave_flowgraph

import (
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// ExecutionKind distinguishes a standing live service from a completed attempt.
type ExecutionKind string

const (
	// ExecutionKindStandingService names a live service placed on Devices or
	// executed by a standing FlowgraphRun.
	ExecutionKindStandingService ExecutionKind = "standing-service"
	// ExecutionKindCompletedAttempt names a historical one-shot run or settled
	// Step activation pinned to its original host, time, and revision.
	ExecutionKindCompletedAttempt ExecutionKind = "completed-attempt"
)

// EvidenceGapCode classifies one piece of missing evidence when reopening a
// pinned result.
type EvidenceGapCode string

const (
	// EvidenceGapHostOffline indicates the recorded host Device is disconnected.
	EvidenceGapHostOffline EvidenceGapCode = "host-offline"
	// EvidenceGapHostMissing indicates the recorded host Device object is absent.
	EvidenceGapHostMissing EvidenceGapCode = "host-missing"
	// EvidenceGapHostUnknown indicates no host Device was recorded for the result.
	EvidenceGapHostUnknown EvidenceGapCode = "host-unknown"
	// EvidenceGapTimeUnknown indicates no observation or start time was recorded.
	EvidenceGapTimeUnknown EvidenceGapCode = "time-unknown"
	// EvidenceGapRevisionUnknown indicates no Flowgraph revision was recorded.
	EvidenceGapRevisionUnknown EvidenceGapCode = "revision-unknown"
	// EvidenceGapLiveLogsUnavailable indicates live logs cannot be read now.
	EvidenceGapLiveLogsUnavailable EvidenceGapCode = "live-logs-unavailable"
	// EvidenceGapTaskMissing indicates the recorded Forge Task object is absent.
	EvidenceGapTaskMissing EvidenceGapCode = "task-missing"
)

// EvidenceGap names one explicit gap in reopened historical evidence.
type EvidenceGap struct {
	// Code identifies the category of missing evidence.
	Code EvidenceGapCode `json:"code"`
	// Detail explains what is unavailable and why.
	Detail string `json:"detail"`
}

// PinnedResultEvidence captures the immutable historical facts of one Flowgraph
// run or activation so reopening it later preserves old host, time, and revision
// even after the live service moves or the original host disconnects.
type PinnedResultEvidence struct {
	// FlowgraphKey is the Flowgraph object key.
	FlowgraphKey string `json:"flowgraphKey"`
	// RunKey is the FlowgraphRun object key, if pinned from a run.
	RunKey string `json:"runKey,omitempty"`
	// NodeID is the node ID the pinned result came from.
	NodeID string `json:"nodeId"`
	// TaskKey is the Forge Task object key for a Step attempt, if known.
	TaskKey string `json:"taskKey,omitempty"`
	// Kind distinguishes a standing service from a completed attempt.
	Kind ExecutionKind `json:"kind"`
	// Attempt is the 1-based attempt number for the Step, when recorded.
	Attempt uint32 `json:"attempt,omitempty"`
	// FlowgraphRevision is the graph revision observed when the result ran.
	FlowgraphRevision uint64 `json:"flowgraphRevision,omitempty"`
	// PreparedRevisionID is the prepared revision ID when applicable.
	PreparedRevisionID string `json:"preparedRevisionId,omitempty"`
	// HostDeviceKey is the Device object key that hosted the pinned result.
	HostDeviceKey string `json:"hostDeviceKey,omitempty"`
	// HostLabel is the display label of HostDeviceKey when pinned.
	HostLabel string `json:"hostLabel,omitempty"`
	// StartedAt is when the run or capture started, if recorded.
	StartedAt *time.Time `json:"startedAt,omitempty"`
	// SettledAt is when the run settled, if recorded.
	SettledAt *time.Time `json:"settledAt,omitempty"`
	// OutputPort is the output port chosen by the attempt, if known.
	OutputPort string `json:"outputPort,omitempty"`
}

// ReopenedEvidence combines an immutable PinnedResultEvidence with the current
// World state, reporting whether the live service moved, whether the old host
// is reachable, and every explicit missing-evidence gap.
type ReopenedEvidence struct {
	// Pinned is the preserved historical evidence snapshot.
	Pinned PinnedResultEvidence `json:"pinned"`
	// CurrentHostDeviceKeys lists where the live node runs now, if placed.
	CurrentHostDeviceKeys []string `json:"currentHostDeviceKeys,omitempty"`
	// ServiceMoved is true when the live node now runs on a different Device.
	ServiceMoved bool `json:"serviceMoved"`
	// HostReachable is true when the pinned host exists and is online.
	HostReachable bool `json:"hostReachable"`
	// LiveLogsAvailable is true when live logs can still be read from the pinned host.
	LiveLogsAvailable bool `json:"liveLogsAvailable"`
	// Gaps lists every explicit missing-evidence condition in deterministic order.
	Gaps []EvidenceGap `json:"gaps,omitempty"`
}

// ClassifyRunExecution returns ExecutionKindStandingService for a standing run
// and ExecutionKindCompletedAttempt for a completed or one-shot attempt.
func ClassifyRunExecution(run *FlowgraphRun) ExecutionKind {
	if run.GetStanding() {
		return ExecutionKindStandingService
	}
	return ExecutionKindCompletedAttempt
}

// PinRunEvidence captures a PinnedResultEvidence snapshot for one node or task
// inside a FlowgraphRun using the run's immutable placement snapshot and
// recorded activation metadata.
func PinRunEvidence(ctx context.Context, ws world.WorldState, runKey, nodeID, taskKey string) (*PinnedResultEvidence, error) {
	// Load the run body at its current revision.
	run, _, err := ReadFlowgraphRun(ctx, ws, runKey)
	if err != nil {
		return nil, err
	}

	// Select the matching activation when a task key or node ID is supplied.
	var matched *FlowgraphActivation
	for _, act := range run.GetActivations() {
		if taskKey != "" && act.GetTaskKey() == taskKey {
			matched = act
			break
		}
		if taskKey == "" && nodeID != "" && act.GetNodeId() == nodeID {
			matched = act
		}
	}
	resolvedNode := nodeID
	if resolvedNode == "" && matched != nil {
		resolvedNode = matched.GetNodeId()
	}

	// Resolve host placement from the run's immutable placement snapshot.
	hostKey := ""
	if resolvedNode != "" {
		devices := placedDeviceKeys(run.GetPlacements()[resolvedNode])
		if len(devices) > 0 {
			hostKey = devices[0]
		}
	}
	hostLabel := ""
	if hostKey != "" {
		if dev, derr := world.LookupObjectBody[s4wave_device.Device](ctx, ws, hostKey); derr == nil && dev != nil {
			hostLabel = dev.GetLabel()
		}
	}

	// Populate revision, attempt, timestamps, and execution classification.
	rev := run.GetFlowgraphRevision()
	prepID := run.GetSelectedPreparedRevisionId()
	var attempt uint32
	outPort := ""
	resolvedTask := taskKey
	if matched != nil {
		if matched.GetFlowgraphRevision() != 0 {
			rev = matched.GetFlowgraphRevision()
		}
		if matched.GetPreparedRevisionId() != "" {
			prepID = matched.GetPreparedRevisionId()
		}
		attempt = matched.GetAttempt()
		outPort = matched.GetOutput()
		if resolvedTask == "" {
			resolvedTask = matched.GetTaskKey()
		}
	}

	// Classify standing vs completed attempt and capture recorded timestamps.
	kind := ClassifyRunExecution(run)
	if matched != nil && matched.GetDone() {
		kind = ExecutionKindCompletedAttempt
	}
	var startedAt, settledAt *time.Time
	if ts := run.GetStartedAt(); ts != nil {
		t := ts.AsTime().UTC()
		startedAt = &t
	}
	if ts := run.GetSettledAt(); ts != nil {
		t := ts.AsTime().UTC()
		settledAt = &t
	}
	if matched != nil && matched.GetCapture().GetCapturedAt() != nil {
		t := matched.GetCapture().GetCapturedAt().AsTime().UTC()
		startedAt = &t
	}

	return &PinnedResultEvidence{
		FlowgraphKey:       run.GetFlowgraphKey(),
		RunKey:             runKey,
		NodeID:             resolvedNode,
		TaskKey:            resolvedTask,
		Kind:               kind,
		Attempt:            attempt,
		FlowgraphRevision:  rev,
		PreparedRevisionID: prepID,
		HostDeviceKey:      hostKey,
		HostLabel:          hostLabel,
		StartedAt:          startedAt,
		SettledAt:          settledAt,
		OutputPort:         outPort,
	}, nil
}

// PinStandingNodeEvidence captures a PinnedResultEvidence snapshot for a
// standing Flowgraph node at the observed snapshot revision and time.
func PinStandingNodeEvidence(ctx context.Context, ws world.WorldState, graphKey, nodeID string, observedAt time.Time) (*PinnedResultEvidence, error) {
	// Read the current graph snapshot and locate the standing node.
	snapshot, err := ReadFlowgraph(ctx, ws, graphKey)
	if err != nil {
		return nil, err
	}
	if _, exists := snapshot.GetState().GetNodes()[nodeID]; !exists {
		return nil, errors.Errorf("Flowgraph node %q not found", nodeID)
	}

	// Capture the current primary Device placement and display label.
	hostKey := ""
	devices := placedDeviceKeys(snapshot.GetPlacements()[nodeID])
	if len(devices) > 0 {
		hostKey = devices[0]
	}
	hostLabel := ""
	if hostKey != "" {
		if dev, derr := world.LookupObjectBody[s4wave_device.Device](ctx, ws, hostKey); derr == nil && dev != nil {
			hostLabel = dev.GetLabel()
		}
	}
	var started *time.Time
	if !observedAt.IsZero() {
		t := observedAt.UTC()
		started = &t
	}

	return &PinnedResultEvidence{
		FlowgraphKey:      graphKey,
		NodeID:            nodeID,
		Kind:              ExecutionKindStandingService,
		FlowgraphRevision: snapshot.GetRevision(),
		HostDeviceKey:     hostKey,
		HostLabel:         hostLabel,
		StartedAt:         started,
	}, nil
}

// ReopenPinnedEvidence inspects a previously pinned result against current
// World state without mutating the pinned host, time, or revision. hostOnline
// reports whether a Device key is currently connected; when nil, an unrevoked
// existing Device is treated as reachable.
func ReopenPinnedEvidence(
	ctx context.Context,
	ws world.WorldState,
	pinned PinnedResultEvidence,
	hostOnline func(deviceKey string) bool,
) (*ReopenedEvidence, error) {
	// Preserve the pinned record verbatim and check current live placement.
	out := &ReopenedEvidence{Pinned: pinned}
	if pinned.FlowgraphKey != "" && pinned.NodeID != "" {
		snap, err := ReadFlowgraph(ctx, ws, pinned.FlowgraphKey)
		if err == nil {
			out.CurrentHostDeviceKeys = placedDeviceKeys(snap.GetPlacements()[pinned.NodeID])
		} else if !isRestrictedOrMissing(ctx, err) {
			return nil, err
		}
	}
	if pinned.HostDeviceKey != "" && len(out.CurrentHostDeviceKeys) > 0 && !slices.Contains(out.CurrentHostDeviceKeys, pinned.HostDeviceKey) {
		out.ServiceMoved = true
	}

	// Report missing revision and timestamp metadata explicitly.
	if pinned.FlowgraphRevision == 0 {
		out.Gaps = append(out.Gaps, EvidenceGap{
			Code:   EvidenceGapRevisionUnknown,
			Detail: "Flowgraph revision was not recorded when this result was pinned",
		})
	}
	if pinned.StartedAt == nil && pinned.SettledAt == nil {
		out.Gaps = append(out.Gaps, EvidenceGap{
			Code:   EvidenceGapTimeUnknown,
			Detail: "observation or start time was not recorded when this result was pinned",
		})
	}

	// Check whether the original host Device still exists and is reachable.
	if pinned.HostDeviceKey == "" {
		out.Gaps = append(out.Gaps, EvidenceGap{
			Code:   EvidenceGapHostUnknown,
			Detail: "original host Device was not recorded for this result",
		})
		out.Gaps = append(out.Gaps, EvidenceGap{
			Code:   EvidenceGapLiveLogsUnavailable,
			Detail: "live logs are unavailable because no host Device was recorded",
		})
	} else {
		dev, err := world.LookupObjectBody[s4wave_device.Device](ctx, ws, pinned.HostDeviceKey)
		switch {
		case err != nil && isRestrictedOrMissing(ctx, err):
			out.Gaps = append(out.Gaps, EvidenceGap{
				Code:   EvidenceGapHostMissing,
				Detail: "recorded host Device " + pinned.HostDeviceKey + " is no longer present in the Space",
			})
			out.Gaps = append(out.Gaps, EvidenceGap{
				Code:   EvidenceGapLiveLogsUnavailable,
				Detail: "live logs are unavailable because recorded host " + pinned.HostDeviceKey + " is absent",
			})
		case err != nil:
			return nil, err
		case dev.GetRevokedAt() != nil || (hostOnline != nil && !hostOnline(pinned.HostDeviceKey)):
			out.Gaps = append(out.Gaps, EvidenceGap{
				Code:   EvidenceGapHostOffline,
				Detail: "recorded host Device " + pinned.HostDeviceKey + " is offline or disconnected",
			})
			out.Gaps = append(out.Gaps, EvidenceGap{
				Code:   EvidenceGapLiveLogsUnavailable,
				Detail: "live logs are unavailable while recorded host " + pinned.HostDeviceKey + " is offline",
			})
		default:
			out.HostReachable = true
			if out.ServiceMoved {
				out.Gaps = append(out.Gaps, EvidenceGap{
					Code:   EvidenceGapLiveLogsUnavailable,
					Detail: "live service moved away from recorded host " + pinned.HostDeviceKey + "; pinned host no longer runs this copy",
				})
			} else {
				out.LiveLogsAvailable = true
			}
		}
	}

	// Verify whether a recorded Task artifact still exists in the World.
	if pinned.TaskKey != "" {
		found, err := ws.HasObject(ctx, pinned.TaskKey)
		if err != nil && !isRestrictedOrMissing(ctx, err) {
			return nil, err
		}
		if err != nil || !found {
			out.Gaps = append(out.Gaps, EvidenceGap{
				Code:   EvidenceGapTaskMissing,
				Detail: "recorded Task " + pinned.TaskKey + " is no longer stored in the Space",
			})
		}
	}
	return out, nil
}
