package s4wave_flowgraph

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// ObjectUse is one node that uses a World object.
type ObjectUse struct {
	// FlowgraphKey is the graph that holds the node.
	FlowgraphKey string
	// NodeID is the graph-local ID of the node.
	NodeID string
	// Placed is set when the node runs on the object, and unset when the node
	// is bound to it.
	Placed bool
	// ReplicaCount is the number of Device copies placed for the node, or zero
	// when the node has no Device placements.
	ReplicaCount int
}

// ObjectUseDetail is one authorized Flowgraph node that uses an object, with
// the graph display name and all placed Device copies for replica inspection.
type ObjectUseDetail struct {
	// FlowgraphKey is the graph that holds the node.
	FlowgraphKey string
	// FlowgraphName is the display name of the graph, or empty when unnamed.
	FlowgraphName string
	// NodeID is the graph-local ID of the node.
	NodeID string
	// Placed is set when the node runs on the object, and unset when bound.
	Placed bool
	// DeviceKeys lists every placed Device object key for the node in sorted order.
	DeviceKeys []string
}

// ReadObjectUses lists the nodes of every authorized Flowgraph in the World
// that are bound to an object or placed on it, by graph and node. Restricted
// or missing graphs are omitted without exposing their existence or count.
// Opening or listing uses starts nothing.
func ReadObjectUses(ctx context.Context, ws world.WorldState, objectKey string) ([]ObjectUse, error) {
	// Collect detailed authorized uses, then project to comparable ObjectUse values.
	details, err := ReadObjectUseDetails(ctx, ws, objectKey)
	if err != nil {
		return nil, err
	}
	uses := make([]ObjectUse, 0, len(details))
	for _, detail := range details {
		uses = append(uses, ObjectUse{
			FlowgraphKey: detail.FlowgraphKey,
			NodeID:       detail.NodeID,
			Placed:       detail.Placed,
			ReplicaCount: len(detail.DeviceKeys),
		})
	}
	return uses, nil
}

// ReadObjectUseDetails lists every authorized Flowgraph node bound to or placed
// on objectKey, including all placed Device replica keys for each matched node.
// Restricted graphs are silently excluded so neither matches nor counts leak.
func ReadObjectUseDetails(ctx context.Context, ws world.WorldState, objectKey string) ([]ObjectUseDetail, error) {
	// Read every authorized Flowgraph key in the Space.
	graphKeys, err := world_types.ListObjectsWithType(ctx, ws, FlowgraphTypeID)
	if err != nil {
		if isRestrictedOrMissing(ctx, err) {
			return nil, nil
		}
		return nil, err
	}

	// Inspect each readable graph, skipping restricted or vanished graphs.
	var details []ObjectUseDetail
	for _, graphKey := range graphKeys {
		snapshot, err := ReadFlowgraph(ctx, ws, graphKey)
		if err != nil {
			if isRestrictedOrMissing(ctx, err) {
				continue
			}
			return nil, err
		}
		for _, nodeID := range slices.Sorted(maps.Keys(snapshot.GetState().GetNodes())) {
			bound := snapshot.GetState().GetNodes()[nodeID].GetObjectKey() == objectKey
			devices := placedDeviceKeys(snapshot.GetPlacements()[nodeID])
			placed := slices.Contains(devices, objectKey)
			if bound || placed {
				details = append(details, ObjectUseDetail{
					FlowgraphKey:  graphKey,
					FlowgraphName: snapshot.GetState().GetName(),
					NodeID:        nodeID,
					Placed:        !bound,
					DeviceKeys:    devices,
				})
			}
		}
	}

	// Return results in deterministic graph and node order.
	slices.SortStableFunc(details, func(a, b ObjectUseDetail) int {
		if c := cmp.Compare(a.FlowgraphKey, b.FlowgraphKey); c != 0 {
			return c
		}
		return cmp.Compare(a.NodeID, b.NodeID)
	})
	return details, nil
}

// ObjectUseFromCapabilityID resolves a Device capability ID created for a
// placed Flowgraph node into its authorized ObjectUseDetail. Restricted or
// absent graphs return found=false without leaking existence.
func ObjectUseFromCapabilityID(ctx context.Context, ws world.WorldState, capabilityID string) (ObjectUseDetail, bool, error) {
	// Parse the Flowgraph key and node ID encoded in the capability ID.
	graphKey, nodeID, ok := ParseNodeCapabilityID(capabilityID)
	if !ok {
		return ObjectUseDetail{}, false, nil
	}

	// Read the graph under the caller's granted World state, hiding restricted graphs.
	snapshot, err := ReadFlowgraph(ctx, ws, graphKey)
	if err != nil {
		if isRestrictedOrMissing(ctx, err) {
			return ObjectUseDetail{}, false, nil
		}
		return ObjectUseDetail{}, false, err
	}
	if _, exists := snapshot.GetState().GetNodes()[nodeID]; !exists {
		return ObjectUseDetail{}, false, nil
	}
	return ObjectUseDetail{
		FlowgraphKey:  graphKey,
		FlowgraphName: snapshot.GetState().GetName(),
		NodeID:        nodeID,
		Placed:        true,
		DeviceKeys:    placedDeviceKeys(snapshot.GetPlacements()[nodeID]),
	}, true, nil
}

// placedDeviceKeys returns the sorted distinct Device keys placed for a node.
func placedDeviceKeys(placements *FlowgraphPlacements) []string {
	var devices []string
	for _, copyPlacement := range placements.GetCopies() {
		if copyPlacement.GetKind() == FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE && copyPlacement.GetObjectKey() != "" {
			devices = append(devices, copyPlacement.GetObjectKey())
		}
	}
	slices.Sort(devices)
	return slices.Compact(devices)
}

// isRestrictedOrMissing reports whether err indicates an absent or unauthorized
// World object rather than context cancellation or storage failure.
func isRestrictedOrMissing(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, world.ErrObjectNotFound) || errors.Is(err, os.ErrPermission) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "access denied")
}
