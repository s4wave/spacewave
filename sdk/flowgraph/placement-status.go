package s4wave_flowgraph

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// ReadPlacementStatuses says, by node ID, what each Device reports about its
// copy of a standing node, and why a node with requirements still waits for a
// Device. A Step and a node with neither have no entry, since a run reports a
// Step. It reads one body per placed Device. While a node waits, it also reads
// the body of every Device and the capacity of every Worker in the World.
func ReadPlacementStatuses(ctx context.Context, ws world.WorldState, graphKey string, snapshot *FlowgraphSnapshot) (map[string]*FlowgraphPlacementStatus, error) {
	// Find the Devices that host a standing node, and the nodes that wait.
	nodes := snapshot.GetState().GetNodes()
	var hosts, waiting []string
	for _, nodeID := range slices.Sorted(maps.Keys(nodes)) {
		node := nodes[nodeID]
		if node.GetTypeId() == StepNodeTypeID || node.GetStep().SizeVT() != 0 {
			continue
		}
		placed := placedDevices(snapshot.GetPlacements()[nodeID])
		hosts = append(hosts, placed...)
		if node.WaitsForPlacement() && len(placed) < int(node.GetRequirements().ReplicaCount()) {
			waiting = append(waiting, nodeID)
		}
	}

	// Read those Devices, or all of them while a node waits for one.
	if len(waiting) != 0 {
		keys, err := world_types.ListObjectsWithType(ctx, ws, s4wave_device.DeviceTypeID)
		if err != nil {
			return nil, err
		}
		hosts = append(hosts, keys...)
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	if len(hosts) == 0 && len(waiting) == 0 {
		return nil, nil
	}
	bodies, err := world.LookupObjectBodies[s4wave_device.Device](ctx, ws, hosts)
	if err != nil {
		return nil, err
	}
	devices := make(map[string]*s4wave_device.Device, len(bodies))
	for i, body := range bodies {
		if body.Exists && body.Body != nil {
			devices[hosts[i]] = body.Body
		}
	}

	// Index each placed Device's capabilities once so multi-node lookups stay O(1).
	deviceCaps := make(map[string]map[string]*s4wave_device.DeviceCapability, len(devices))
	statuses := make(map[string]*FlowgraphPlacementStatus)
	for nodeID, node := range nodes {
		if node.GetTypeId() == StepNodeTypeID || node.GetStep().SizeVT() != 0 {
			continue
		}
		for _, deviceKey := range placedDevices(snapshot.GetPlacements()[nodeID]) {
			status := statuses[nodeID]
			if status == nil {
				status = &FlowgraphPlacementStatus{}
				statuses[nodeID] = status
			}
			caps, indexed := deviceCaps[deviceKey]
			if !indexed {
				caps = indexDeviceCapabilities(devices[deviceKey])
				deviceCaps[deviceKey] = caps
			}
			status.Copies = append(status.Copies, readCopyStatus(deviceKey, devices[deviceKey], caps, NodeCapabilityID(graphKey, nodeID)))
		}
	}
	if len(waiting) == 0 {
		return statuses, nil
	}

	// Say what the nearest Device lacks for each node that waits.
	capacities, err := forge_runtime.ListWorkerCapacities(ctx, ws)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	workers := make(map[string]*forge_runtime.WorkerCapacity, len(capacities))
	for _, capacity := range capacities {
		owner := capacity.GetOwnerDeviceObjectKey()
		if owner == "" {
			continue
		}
		if prev := workers[owner]; prev != nil && prev.OwnerClaimActive(now) == nil && capacity.OwnerClaimActive(now) != nil {
			continue
		}
		workers[owner] = capacity
	}
	for _, nodeID := range waiting {
		if statuses[nodeID] == nil {
			statuses[nodeID] = &FlowgraphPlacementStatus{}
		}
		statuses[nodeID].Waiting = waitingReason(nodes[nodeID], placedDevices(snapshot.GetPlacements()[nodeID]), devices, workers)
	}
	return statuses, nil
}

// placedDevices lists the Devices that placements put a node on.
func placedDevices(placements *FlowgraphPlacements) []string {
	var keys []string
	for _, placed := range placements.GetCopies() {
		if placed.GetKind() == FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE {
			keys = append(keys, placed.GetObjectKey())
		}
	}
	return keys
}

// indexDeviceCapabilities indexes a Device's capabilities by ID, keeping the
// first matching entry as a linear scan does.
func indexDeviceCapabilities(device *s4wave_device.Device) map[string]*s4wave_device.DeviceCapability {
	if device == nil || len(device.GetCapabilities()) == 0 {
		return nil
	}
	byID := make(map[string]*s4wave_device.DeviceCapability, len(device.GetCapabilities()))
	for _, capability := range device.GetCapabilities() {
		id := capability.GetId()
		if _, exists := byID[id]; !exists {
			byID[id] = capability
		}
	}
	return byID
}

// readCopyStatus returns what a Device reports about the node its capability
// shows. device is nil when its object does not exist.
func readCopyStatus(
	deviceKey string,
	device *s4wave_device.Device,
	caps map[string]*s4wave_device.DeviceCapability,
	capabilityID string,
) *FlowgraphCopyStatus {
	// Copy the state the Device reports, or say why there is none.
	status := &FlowgraphCopyStatus{DeviceKey: deviceKey}
	if device == nil {
		status.Detail = "The Device does not exist"
		return status
	}
	if capability, ok := caps[capabilityID]; ok {
		status.State, status.Detail = capability.GetState(), capability.GetDetail()
		return status
	}
	status.Detail = "The Device has not reported this node"
	return status
}

// fit is how much of a node's requirements a Device meets, in the order a claim
// checks them.
type fit int

const (
	// fitNone is a Device without the required labels.
	fitNone fit = iota
	// fitLabels is a Device with the labels and no running Forge Worker.
	fitLabels
	// fitWorker is a Device whose Worker cannot admit the node now.
	fitWorker
	// fitAll is a Device that meets every requirement the World records.
	fitAll
)

// waitingReason says what the Device nearest to a node's requirements lacks.
// Devices the node is already placed on are left out, since a Device holds one
// copy.
func waitingReason(
	node *FlowgraphNode,
	placed []string,
	devices map[string]*s4wave_device.Device,
	workers map[string]*forge_runtime.WorkerCapacity,
) string {
	// Keep the first Device, by key, that meets the most requirements.
	requirements := node.GetRequirements()
	holds := make(map[string]bool, len(placed))
	for _, deviceKey := range placed {
		holds[deviceKey] = true
	}
	best, reason, free := fitNone, "", false
	for _, deviceKey := range slices.Sorted(maps.Keys(devices)) {
		device := devices[deviceKey]
		if holds[deviceKey] || device.GetRevokedAt() != nil {
			continue
		}
		free = true
		if !requirements.MatchesLabels(device.EffectiveLabels(deviceKey)) {
			continue
		}
		reached, why := workerFit(node, workers[deviceKey])
		if reached > best {
			best, reason = reached, cmp.Or(device.GetLabel(), deviceKey)+" "+why
		}
	}

	// Name the labels when no Device has them.
	switch {
	case !free && len(placed) != 0:
		return "No other Device is in this Space"
	case !free:
		return "No Device is in this Space"
	case best == fitNone:
		labels := make([]string, 0, len(requirements.GetMatchLabels()))
		for _, key := range slices.Sorted(maps.Keys(requirements.GetMatchLabels())) {
			labels = append(labels, key+"="+requirements.GetMatchLabels()[key])
		}
		return "No free Device has the labels " + strings.Join(labels, ", ")
	}
	return reason
}

// workerFit says how far a Device that has the labels gets with worker, which
// is nil when it offers none, and what it still lacks. No write marks an expired
// Worker lease, so a watch reads it at the next change.
func workerFit(node *FlowgraphNode, worker *forge_runtime.WorkerCapacity) (fit, string) {
	if worker == nil || worker.OwnerClaimActive(time.Now()) != nil {
		return fitLabels, "has no running Forge Worker"
	}
	if _, err := worker.Admits(node.GetRequirements().CapacityRequest(worker)); err != nil {
		return fitWorker, "cannot take it: " + err.Error()
	}
	return fitAll, "fits but has not taken it. Its Device policy must allow node type " + strconv.Quote(node.GetTypeId())
}
