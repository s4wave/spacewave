//go:build !js

package s4wave_flowgraph_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// restrictedWorldState wraps a WorldState and denies reads on named object keys.
type restrictedWorldState struct {
	world.WorldState
	denied map[string]bool
}

// GetObject denies access to keys in denied with os.ErrPermission.
func (r *restrictedWorldState) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	if r.denied[key] {
		return nil, false, os.ErrPermission
	}
	return r.WorldState.GetObject(ctx, key)
}

// HasObject denies access to keys in denied with os.ErrPermission.
func (r *restrictedWorldState) HasObject(ctx context.Context, key string) (bool, error) {
	if r.denied[key] {
		return false, os.ErrPermission
	}
	return r.WorldState.HasObject(ctx, key)
}

// putTestObject writes one typed block into ws for test setup.
func putTestObject(t *testing.T, ws world.WorldState, key, typeID string, body block.Block) {
	t.Helper()
	_, _, err := world.AccessWorldObject(t.Context(), ws, key, true, func(cursor *block.Cursor) error {
		cursor.ClearAllRefs()
		cursor.SetBlock(body, true)
		return nil
	})
	if err == nil && typeID != "" {
		err = world_types.SetObjectType(t.Context(), ws, key, typeID)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestObjectUsesReplicasAndRestrictedHiding verifies zero, one, and several
// matches including two replicas, Camera capability resolution, and that
// restricted Flowgraphs and their counts are completely hidden.
func TestObjectUsesReplicasAndRestrictedHiding(t *testing.T) {
	// Set up Devices and three Flowgraphs: public-a, public-b (2 replicas), and secret.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := tb.WorldState
	putTestObject(t, ws, "devices/a", s4wave_device.DeviceTypeID, &s4wave_device.Device{Label: "edge-a"})
	putTestObject(t, ws, "devices/b", s4wave_device.DeviceTypeID, &s4wave_device.Device{Label: "edge-b"})

	// Create authorized Flowgraphs and one restricted Flowgraph using the same Device.
	for _, spec := range []struct {
		key  string
		name string
	}{
		{"flowgraph/cam", "Camera pipeline"},
		{"flowgraph/replicated", "Replicated service"},
		{"flowgraph/secret", "Private workload"},
	} {
		if _, _, err := ws.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: spec.key, Name: spec.name}, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := flowgraph.UpdateFlowgraph(ctx, ws, "flowgraph/cam", &flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*flowgraph.FlowgraphNode{
			"front-cam": {TypeId: flowgraph.CameraNodeTypeID, ObjectKey: "camera/front"},
		},
		SetPlacements: map[string]*flowgraph.FlowgraphPlacements{
			"front-cam": {Copies: []*flowgraph.FlowgraphPlacement{{
				Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "devices/a",
			}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := flowgraph.UpdateFlowgraph(ctx, ws, "flowgraph/replicated", &flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*flowgraph.FlowgraphNode{
			"relay": {
				TypeId: flowgraph.TCPPortNodeTypeID,
				RequirementsPresence: &flowgraph.FlowgraphNode_Requirements{
					Requirements: &flowgraph.FlowgraphRequirements{Replicas: 2},
				},
			},
		},
		SetPlacements: map[string]*flowgraph.FlowgraphPlacements{
			"relay": {Copies: []*flowgraph.FlowgraphPlacement{
				{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "devices/a"},
				{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "devices/b"},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := flowgraph.UpdateFlowgraph(ctx, ws, "flowgraph/secret", &flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*flowgraph.FlowgraphNode{
			"hidden": {TypeId: flowgraph.TCPPortNodeTypeID},
		},
		SetPlacements: map[string]*flowgraph.FlowgraphPlacements{
			"hidden": {Copies: []*flowgraph.FlowgraphPlacement{{
				Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "devices/a",
			}}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Verify scoped viewer sees zero, one, and two-replica matches while hiding secret.
	scoped := &restrictedWorldState{WorldState: ws, denied: map[string]bool{"flowgraph/secret": true}}
	emptyUses, err := flowgraph.ReadObjectUseDetails(ctx, scoped, "devices/unused")
	if err != nil || len(emptyUses) != 0 {
		t.Fatalf("unused uses = %v, %v; want empty", emptyUses, err)
	}
	camUses, err := flowgraph.ReadObjectUseDetails(ctx, scoped, "camera/front")
	if err != nil || len(camUses) != 1 || camUses[0].FlowgraphKey != "flowgraph/cam" || camUses[0].NodeID != "front-cam" {
		t.Fatalf("camera uses = %+v, %v", camUses, err)
	}
	devUses, err := flowgraph.ReadObjectUseDetails(ctx, scoped, "devices/a")
	if err != nil {
		t.Fatal(err)
	}
	if len(devUses) != 2 {
		t.Fatalf("authorized device uses = %d (%+v), want 2 (restricted graph must be hidden)", len(devUses), devUses)
	}
	if !slices.Equal(devUses[1].DeviceKeys, []string{"devices/a", "devices/b"}) {
		t.Fatalf("replicated devices = %v, want [devices/a devices/b]", devUses[1].DeviceKeys)
	}

	// Verify capability resolution hides restricted Flowgraphs and resolves authorized ones.
	capDetail, ok, err := flowgraph.ObjectUseFromCapabilityID(ctx, scoped, flowgraph.NodeCapabilityID("flowgraph/cam", "front-cam"))
	if err != nil || !ok || capDetail.FlowgraphKey != "flowgraph/cam" {
		t.Fatalf("authorized capability = %+v, %v, %v", capDetail, ok, err)
	}
	if _, ok, err := flowgraph.ObjectUseFromCapabilityID(ctx, scoped, flowgraph.NodeCapabilityID("flowgraph/secret", "hidden")); err != nil || ok {
		t.Fatalf("restricted capability must be hidden: ok=%v err=%v", ok, err)
	}
}

// TestStandingServiceVsCompletedAttemptPinnedEvidence verifies standing vs
// completed attempt classification, moving a live service, disconnecting the
// old host, and reopening pinned evidence with preserved host/time/revision and
// explicit missing-evidence gaps.
func TestStandingServiceVsCompletedAttemptPinnedEvidence(t *testing.T) {
	// Set up two Devices and a Flowgraph initially placed on devices/host-a.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := tb.WorldState
	putTestObject(t, ws, "devices/host-a", s4wave_device.DeviceTypeID, &s4wave_device.Device{Label: "host-a"})
	putTestObject(t, ws, "devices/host-b", s4wave_device.DeviceTypeID, &s4wave_device.Device{Label: "host-b"})
	const graphKey = "flowgraph/service"
	if _, _, err := ws.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "Service"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*flowgraph.FlowgraphNode{"svc": {TypeId: flowgraph.TCPPortNodeTypeID}},
		SetPlacements: map[string]*flowgraph.FlowgraphPlacements{
			"svc": {Copies: []*flowgraph.FlowgraphPlacement{{
				Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "devices/host-a",
			}}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Compare standing run vs completed attempt classification.
	standingRun := &flowgraph.FlowgraphRun{Standing: true, FlowgraphKey: graphKey}
	if got := flowgraph.ClassifyRunExecution(standingRun); got != flowgraph.ExecutionKindStandingService {
		t.Fatalf("standing classification = %q, want %q", got, flowgraph.ExecutionKindStandingService)
	}
	started := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	settled := started.Add(4 * time.Second)
	const runKey = "flowgraph-run/attempt-1"
	completedRun := &flowgraph.FlowgraphRun{
		FlowgraphKey:      graphKey,
		FlowgraphRevision: 2,
		Standing:          false,
		State:             flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE,
		StartedAt:         timestamppb.New(started),
		SettledAt:         timestamppb.New(settled),
		Placements: map[string]*flowgraph.FlowgraphPlacements{
			"svc": {Copies: []*flowgraph.FlowgraphPlacement{{
				Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "devices/host-a",
			}}},
		},
		Activations: []*flowgraph.FlowgraphActivation{{
			NodeId:            "svc",
			TaskKey:           "forge/task/missing-1",
			Done:              true,
			Output:            "ok",
			FlowgraphRevision: 2,
			Attempt:           1,
		}},
	}
	putTestObject(t, ws, runKey, flowgraph.FlowgraphRunTypeID, completedRun)
	pinned, err := flowgraph.PinRunEvidence(ctx, ws, runKey, "svc", "forge/task/missing-1")
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Kind != flowgraph.ExecutionKindCompletedAttempt || pinned.HostDeviceKey != "devices/host-a" || pinned.FlowgraphRevision != 2 {
		t.Fatalf("pinned = %+v", pinned)
	}

	// Move the live service to devices/host-b and disconnect devices/host-a.
	if _, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		SetPlacements: map[string]*flowgraph.FlowgraphPlacements{
			"svc": {Copies: []*flowgraph.FlowgraphPlacement{{
				Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "devices/host-b",
			}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := flowgraph.ReopenPinnedEvidence(ctx, ws, *pinned, func(deviceKey string) bool {
		return deviceKey == "devices/host-b"
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify old host, time, and revision are preserved and gaps are explicit.
	if reopened.Pinned.HostDeviceKey != "devices/host-a" || !reopened.Pinned.StartedAt.Equal(started) || reopened.Pinned.FlowgraphRevision != 2 {
		t.Fatalf("pinned metadata mutated: %+v", reopened.Pinned)
	}
	if !reopened.ServiceMoved || !slices.Equal(reopened.CurrentHostDeviceKeys, []string{"devices/host-b"}) {
		t.Fatalf("service move not detected: %+v", reopened)
	}
	if reopened.HostReachable || reopened.LiveLogsAvailable {
		t.Fatalf("disconnected host must not report reachable/live logs: %+v", reopened)
	}
	var codes []flowgraph.EvidenceGapCode
	for _, g := range reopened.Gaps {
		codes = append(codes, g.Code)
	}
	for _, want := range []flowgraph.EvidenceGapCode{
		flowgraph.EvidenceGapHostOffline,
		flowgraph.EvidenceGapLiveLogsUnavailable,
		flowgraph.EvidenceGapTaskMissing,
	} {
		if !slices.Contains(codes, want) {
			t.Fatalf("gaps = %v, missing %q", codes, want)
		}
	}
}

// TestManagedNodeOwnershipRefreshReplaceAndStaleReject verifies user cable
// edits, managed node ownership, permitted monitor attachment surviving a
// refresh, broken-connection repair recording on replace without silent
// retargeting, and optimistic-concurrency stale-edit rejection.
func TestManagedNodeOwnershipRefreshReplaceAndStaleReject(t *testing.T) {
	// Author a managed workload node and a user monitor node reading its output.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := tb.WorldState
	const graphKey = "flowgraph/managed"
	if _, _, err := ws.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "Managed"}, ""); err != nil {
		t.Fatal(err)
	}
	managedNode := func(version string) *flowgraph.FlowgraphNode {
		return &flowgraph.FlowgraphNode{
			TypeId: "workload/pod",
			Parameters: map[string]string{
				flowgraph.ParamOwner:     "workload-controller",
				flowgraph.ParamManagedBy: "workload/pod",
				flowgraph.ParamOwnerKey:  "pods/default/app",
				"image":                  "app:" + version,
			},
			Ports: []*flowgraph.FlowgraphPort{{
				Name:      "logs",
				Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
				TypeId:    "stream",
			}},
		}
	}
	monitorNode := &flowgraph.FlowgraphNode{
		TypeId: flowgraph.TCPPortNodeTypeID,
		Ports: []*flowgraph.FlowgraphPort{{
			Name:      "in",
			Direction: flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    "stream",
		}},
	}
	snap1, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*flowgraph.FlowgraphNode{
			"pod-v1":  managedNode("v1"),
			"monitor": monitorNode,
		},
		SetConnections: map[string]*flowgraph.FlowgraphConnection{
			"watch-logs": {OutputNode: "pod-v1", OutputPort: "logs", InputNode: "monitor", InputPort: "in"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify ownership classification and monitor inspection.
	owner := flowgraph.ClassifyNodeOwnership("pod-v1", snap1.GetState().GetNodes()["pod-v1"])
	if !owner.Managed || owner.Owner != "workload-controller" || owner.EditableVia != "workload/pod" {
		t.Fatalf("managed owner = %+v", owner)
	}
	conns1, err := flowgraph.InspectFlowgraphConnections(ctx, ws, graphKey, snap1)
	if err != nil || len(conns1) != 1 || !conns1[0].IsMonitor || !conns1[0].Survives || conns1[0].NeedsRepair {
		t.Fatalf("initial connection inspection = %+v, %v", conns1, err)
	}

	// Refresh the managed node in place: the attached monitor survives.
	snap2, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: snap1.GetRevision(),
		SetNodes:         map[string]*flowgraph.FlowgraphNode{"pod-v1": managedNode("v2")},
	})
	if err != nil {
		t.Fatal(err)
	}
	conns2, err := flowgraph.InspectFlowgraphConnections(ctx, ws, graphKey, snap2)
	if err != nil || len(conns2) != 1 || !conns2[0].Survives || conns2[0].NeedsRepair {
		t.Fatalf("refreshed connection inspection = %+v, %v", conns2, err)
	}

	// Reject a stale edit composed against snap1's revision.
	_, err = flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: snap1.GetRevision(),
		SetConnections: map[string]*flowgraph.FlowgraphConnection{
			"stale": {OutputNode: "pod-v1", OutputPort: "logs", InputNode: "monitor", InputPort: "in"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("stale edit error = %v, want StaleRevisionError", err)
	}

	// Replace the managed node: monitor is NOT silently retargeted; broken link is recorded.
	snap3, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: snap2.GetRevision(),
		RemoveNodeIds:    []string{"pod-v1"},
		SetNodes:         map[string]*flowgraph.FlowgraphNode{"pod-v2": managedNode("v3")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap3.GetState().GetConnections()) != 0 {
		t.Fatalf("monitor must not be silently retargeted: %+v", snap3.GetState().GetConnections())
	}
	conns3, err := flowgraph.InspectFlowgraphConnections(ctx, ws, graphKey, snap3)
	if err != nil || len(conns3) != 1 || !conns3[0].Broken || !conns3[0].NeedsRepair || conns3[0].InputNode != "monitor" {
		t.Fatalf("replaced connection inspection = %+v, %v", conns3, err)
	}

	// Explicit user repair rewires monitor to pod-v2 and clears the broken record.
	snap4, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: snap3.GetRevision(),
		SetConnections: map[string]*flowgraph.FlowgraphConnection{
			"watch-logs-v2": {OutputNode: "pod-v2", OutputPort: "logs", InputNode: "monitor", InputPort: "in"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	conns4, err := flowgraph.InspectFlowgraphConnections(ctx, ws, graphKey, snap4)
	if err != nil || len(conns4) != 1 || conns4[0].Broken || conns4[0].NeedsRepair || !conns4[0].Survives {
		t.Fatalf("repaired connection inspection = %+v, %v", conns4, err)
	}
}

// TestWaitingNodeTraceParityAndMissingLink verifies canonical trace identities,
// unmet requirements, first missing link at its source, and 403/503 denials.
func TestWaitingNodeTraceParityAndMissingLink(t *testing.T) {
	// Set up a labeled Device with an undersized Worker and a waiting node.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := tb.WorldState
	putTestObject(t, ws, "devices/edge", s4wave_device.DeviceTypeID, &s4wave_device.Device{
		Label:  "edge",
		Labels: map[string]string{"gpu": "true"},
	})
	putTestObject(t, ws, "pods/default/wait", "workload/pod", &s4wave_device.Device{Label: "wait-pod"})
	putTestObject(t, ws, forge_runtime.BuildWorkerCapacityObjectKey("forge/worker/edge"), "", &forge_runtime.WorkerCapacity{
		WorkerObjectKey:      "forge/worker/edge",
		OwnerDeviceObjectKey: "devices/edge",
		OwnerState:           forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE,
		OwnerLeaseExpiresAt:  timestamppb.New(time.Now().Add(time.Hour)),
		Backends:             []string{"docker"},
		MilliCpuTotal:        500,
	})
	const graphKey = "flowgraph/wait"
	if _, _, err := ws.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "Waiting"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*flowgraph.FlowgraphNode{
			"worker-pod": {
				TypeId:    flowgraph.CameraNodeTypeID,
				ObjectKey: "pods/default/wait",
				RequirementsPresence: &flowgraph.FlowgraphNode_Requirements{
					Requirements: &flowgraph.FlowgraphRequirements{
						MilliCpu:    2000,
						MatchLabels: map[string]string{"gpu": "true"},
					},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Trace as a read-only unauthorized reader (403) and an authorized reader (503 unplaced).
	deniedTraces, err := flowgraph.TraceObject(ctx, ws, "pods/default/wait", flowgraph.TraceOptions{
		CanEdit:     false,
		CanReadLogs: false,
	})
	if err != nil || len(deniedTraces) != 1 {
		t.Fatalf("denied traces = %+v, %v", deniedTraces, err)
	}
	tr := deniedTraces[0]
	if tr.State != "waiting" || tr.FirstMissingLink == nil || tr.FirstMissingLink.Source != "forge-capacity" {
		t.Fatalf("first missing link = %+v (state=%q)", tr.FirstMissingLink, tr.State)
	}
	if len(tr.UnmetRequirements) != 1 || !strings.Contains(tr.UnmetRequirements[0], "2000") {
		t.Fatalf("unmet requirements = %v", tr.UnmetRequirements)
	}
	for _, act := range tr.Actions {
		if (act.Action == "edit" || act.Action == "read-logs") && (act.Allowed || act.DeniedCode != 403) {
			t.Fatalf("unauthorized action %q = %+v, want 403", act.Action, act)
		}
	}

	authTraces, err := flowgraph.TraceObject(ctx, ws, "pods/default/wait", flowgraph.TraceOptions{
		CanEdit:     true,
		CanReadLogs: true,
	})
	if err != nil || len(authTraces) != 1 {
		t.Fatalf("auth traces = %+v, %v", authTraces, err)
	}
	for _, act := range authTraces[0].Actions {
		if (act.Action == "open-port" || act.Action == "read-logs") && (act.Allowed || act.DeniedCode != 503) {
			t.Fatalf("unplaced action %q = %+v, want 503", act.Action, act)
		}
	}
}

// TestDescribeNodeCostTimeMoneyAndExternal verifies upfront cost classification.
func TestDescribeNodeCostTimeMoneyAndExternal(t *testing.T) {
	// Check a paid model Step with spend cap and external side effect.
	node := &flowgraph.FlowgraphNode{
		TypeId: flowgraph.StepNodeTypeID,
		StepPresence: &flowgraph.FlowgraphNode_Step{
			Step: &flowgraph.FlowgraphStep{
				Bound: &flowgraph.FlowgraphBound{MaxSpend: 500},
				Effect: &flowgraph.FlowgraphEffect{
					Kinds: []flowgraph.FlowgraphEffectKind{
						flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_MODEL,
						flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL,
					},
					Summary: "Classifies frame and alerts room",
				},
			},
		},
	}
	cost := flowgraph.DescribeNodeCost(node)
	if !cost.CostsMoney || !cost.CostsTime || !cost.HasExternalEffect || len(cost.Items) < 3 {
		t.Fatalf("cost summary = %+v", cost)
	}
}

// TestScriptStepBindingCompareAttemptsAndHelp verifies binding a script Step,
// comparing text logs with structured output across attempts, preserving
// earlier labeled results on a subsequent failure, and opening Help.
func TestScriptStepBindingCompareAttemptsAndHelp(t *testing.T) {
	// Build a bound script Step node and resolve its operation Help.
	node := flowgraph.NewScriptStepNode(flowgraph.ScriptBindingSpec{
		Command:    "python3 check_frames.py --gap 500ms",
		Revision:   "abc1234",
		Help:       "Detects dropped frames and prints JSON summary on result.",
		SampleArgs: "--gap 500ms clip.mp4",
	})
	help := flowgraph.ResolveOperationHelp(node)
	if help.Title != "Script command" || !strings.Contains(help.Summary, "dropped frames") || help.Example != "--gap 500ms clip.mp4" {
		t.Fatalf("help = %+v", help)
	}

	// Compare attempt 1 (succeeded, rev 2) with attempt 2 (failed, rev 3).
	run := &flowgraph.FlowgraphRun{
		FlowgraphKey:      "flowgraph/scripts",
		FlowgraphRevision: 3,
		PausedNode:        "check",
		PauseReason:       "exit status 2: missing input file",
		Activations: []*flowgraph.FlowgraphActivation{
			{NodeId: "check", TaskKey: "task/1", Done: true, Output: "result", FlowgraphRevision: 2, Attempt: 1},
			{NodeId: "check", TaskKey: "task/2", Done: true, Output: "", FlowgraphRevision: 3, Attempt: 2},
		},
	}
	attempts := flowgraph.CompareScriptAttempts(run, "check", map[string]flowgraph.AttemptArtifact{
		"task/1": {TextLog: "scanned 120 frames\n", StructuredBytes: []byte(`{"dropped":0}`)},
		"task/2": {TextLog: "error: clip.mp4 not found\n", FailureReason: "exit status 2"},
	})
	if len(attempts) != 2 {
		t.Fatalf("attempts = %+v, want 2", attempts)
	}
	if attempts[0].Label != "Attempt #1 (rev 2)" || !attempts[0].Succeeded || attempts[0].StructuredOutput == nil {
		t.Fatalf("attempt 1 must remain preserved and labeled: %+v", attempts[0])
	}
	if attempts[1].Label != "Attempt #2 (rev 3)" || attempts[1].Succeeded || attempts[1].FailureReason != "exit status 2" || !attempts[1].HelpAvailable {
		t.Fatalf("attempt 2 failure state = %+v", attempts[1])
	}
}

// TestScriptStepConfigJSONEscapesControlBytes verifies script target config
// JSON escapes control bytes with RFC 8259 \u00XX sequences.
func TestScriptStepConfigJSONEscapesControlBytes(t *testing.T) {
	// Build a script node whose command contains control bytes including ANSI ESC.
	cmd := "printf '\x1b[32mok\x1b[0m\a\v\x7f'"
	node := flowgraph.NewScriptStepNode(flowgraph.ScriptBindingSpec{
		Command:  cmd,
		Revision: "rev-\x1b-1",
	})
	cfg := node.GetStep().GetTarget().GetExec().GetController().GetConfig()
	if strings.Contains(string(cfg), `\x1b`) || strings.Contains(string(cfg), `\a`) {
		t.Fatalf("config JSON contains invalid Go escape: %s", string(cfg))
	}
	val, err := fastjson.ParseBytes(cfg)
	if err != nil {
		t.Fatalf("config JSON failed RFC 8259 parse: %v\n%s", err, string(cfg))
	}
	if got := string(val.GetStringBytes("command")); got != cmd {
		t.Fatalf("round-tripped command = %q, want %q", got, cmd)
	}
}
