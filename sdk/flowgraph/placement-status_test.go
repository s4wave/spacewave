//go:build !js

package s4wave_flowgraph_test

import (
	"testing"
	"time"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestPlacementStatus walks one waiting node through each reason no Device takes
// it, and checks that a placed node shows what its Device reports.
func TestPlacementStatus(t *testing.T) {
	// Author a node that needs a labeled Device, and one placed by name.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := tb.WorldState
	const graphKey, deviceKey, workerKey = "flowgraph/first", "devices/laptop", "forge/worker/laptop"
	put := func(key, typeID string, body block.Block) {
		t.Helper()
		_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(cursor *block.Cursor) error {
			cursor.ClearAllRefs()
			cursor.SetBlock(body, true)
			return nil
		})
		if err == nil && typeID != "" {
			err = world_types.SetObjectType(ctx, ws, key, typeID)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	needs := &flowgraph.FlowgraphNode{TypeId: flowgraph.CameraNodeTypeID, RequirementsPresence: &flowgraph.FlowgraphNode_Requirements{
		Requirements: &flowgraph.FlowgraphRequirements{MilliCpu: 2000, MatchLabels: map[string]string{"gpu": "true"}},
	}}
	snapshot := &flowgraph.FlowgraphSnapshot{
		State: &flowgraph.Flowgraph{Nodes: map[string]*flowgraph.FlowgraphNode{
			"needs": needs,
			"named": {TypeId: flowgraph.TCPPortNodeTypeID},
		}},
		Placements: map[string]*flowgraph.FlowgraphPlacements{"named": {Copies: []*flowgraph.FlowgraphPlacement{{
			Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: deviceKey,
		}}}},
	}
	read := func(state s4wave_device.DeviceCapabilityState, detail, waiting string) {
		t.Helper()
		statuses, err := flowgraph.ReadPlacementStatuses(ctx, ws, graphKey, snapshot)
		if err != nil {
			t.Fatal(err)
		}
		want := &flowgraph.FlowgraphPlacementStatus{Copies: []*flowgraph.FlowgraphCopyStatus{{DeviceKey: deviceKey, State: state, Detail: detail}}}
		if got := statuses["named"]; !got.EqualVT(want) {
			t.Fatalf("named status = %v, want %v", got, want)
		}
		if got := statuses["needs"].GetWaiting(); got != waiting {
			t.Fatalf("waiting = %q, want %q", got, waiting)
		}
	}
	unknown := s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_UNKNOWN
	read(unknown, "The Device does not exist", "No Device is in this Space")

	// Join a Device without the label.
	device := &s4wave_device.Device{Label: "laptop"}
	put(deviceKey, s4wave_device.DeviceTypeID, device)
	read(unknown, "The Device has not reported this node", "No free Device has the labels gpu=true")

	// Label it, and let it refuse the named node.
	device = device.CloneVT()
	device.Labels = map[string]string{"gpu": "true"}
	device.Capabilities = []*s4wave_device.DeviceCapability{{
		Id:     flowgraph.NodeCapabilityID(graphKey, "named"),
		State:  s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED,
		Detail: "not allowed",
	}}
	put(deviceKey, "", device)
	rejected := s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	read(rejected, "not allowed", "laptop has no running Forge Worker")

	// Offer a Worker that is too small, then one that fits.
	capacity := &forge_runtime.WorkerCapacity{
		WorkerObjectKey:      workerKey,
		OwnerDeviceObjectKey: deviceKey,
		OwnerState:           forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE,
		OwnerLeaseExpiresAt:  timestamppb.New(time.Now().Add(time.Hour)),
		Backends:             []string{"docker"},
		MilliCpuTotal:        1000,
	}
	put(forge_runtime.BuildWorkerCapacityObjectKey(workerKey), "", capacity)
	read(rejected, "not allowed", "laptop cannot take it: requests 2000 milli-CPU, Worker offers 1000: "+forge_runtime.ErrCapacityNeverFits.Error())
	capacity = capacity.CloneVT()
	capacity.MilliCpuTotal = 4000
	put(forge_runtime.BuildWorkerCapacityObjectKey(workerKey), "", capacity)
	read(rejected, "not allowed", `laptop fits but has not taken it. Its Device policy must allow node type "camera"`)

	// A placed copy ends the wait.
	snapshot.Placements["needs"] = snapshot.Placements["named"]
	read(rejected, "not allowed", "")
}

// TestPlacementStatusPrefersActiveLeaseOverExpired verifies that an expired
// WorkerCapacity listed after an active one does not hide the active lease.
func TestPlacementStatusPrefersActiveLeaseOverExpired(t *testing.T) {
	// Build a World with one labeled Device and two WorkerCapacity records.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := tb.WorldState
	const graphKey, deviceKey = "flowgraph/leases", "devices/laptop"
	put := func(key, typeID string, body block.Block) {
		t.Helper()
		_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(cursor *block.Cursor) error {
			cursor.ClearAllRefs()
			cursor.SetBlock(body, true)
			return nil
		})
		if err == nil && typeID != "" {
			err = world_types.SetObjectType(ctx, ws, key, typeID)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	put(deviceKey, s4wave_device.DeviceTypeID, &s4wave_device.Device{
		Label:  "laptop",
		Labels: map[string]string{"gpu": "true"},
	})
	now := time.Now()
	put(forge_runtime.BuildWorkerCapacityObjectKey("forge/worker/a-active"), "", &forge_runtime.WorkerCapacity{
		WorkerObjectKey:      "forge/worker/a-active",
		OwnerDeviceObjectKey: deviceKey,
		OwnerState:           forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE,
		OwnerLeaseExpiresAt:  timestamppb.New(now.Add(time.Hour)),
		Backends:             []string{"docker"},
		MilliCpuTotal:        4000,
	})
	put(forge_runtime.BuildWorkerCapacityObjectKey("forge/worker/z-expired"), "", &forge_runtime.WorkerCapacity{
		WorkerObjectKey:      "forge/worker/z-expired",
		OwnerDeviceObjectKey: deviceKey,
		OwnerState:           forge_runtime.CapacityOwnerState_CAPACITY_OWNER_STATE_ACTIVE,
		OwnerLeaseExpiresAt:  timestamppb.New(now.Add(-time.Hour)),
		Backends:             []string{"docker"},
		MilliCpuTotal:        4000,
	})

	// Verify the waiting reason uses the active lease rather than the expired one.
	snapshot := &flowgraph.FlowgraphSnapshot{
		State: &flowgraph.Flowgraph{Nodes: map[string]*flowgraph.FlowgraphNode{
			"needs": {TypeId: flowgraph.CameraNodeTypeID, RequirementsPresence: &flowgraph.FlowgraphNode_Requirements{
				Requirements: &flowgraph.FlowgraphRequirements{MilliCpu: 2000, MatchLabels: map[string]string{"gpu": "true"}},
			}},
		}},
	}
	statuses, err := flowgraph.ReadPlacementStatuses(ctx, ws, graphKey, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	want := `laptop fits but has not taken it. Its Device policy must allow node type "camera"`
	if got := statuses["needs"].GetWaiting(); got != want {
		t.Fatalf("waiting = %q, want %q", got, want)
	}
}
