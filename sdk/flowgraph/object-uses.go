package s4wave_flowgraph

import (
	"cmp"
	"context"
	"maps"
	"slices"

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
}

// ReadObjectUses lists the nodes of every Flowgraph in the World that are bound
// to an object or placed on it, by graph and node. A binding is a body field
// with no graph edge, so this reads the body of each Flowgraph once. It starts
// nothing. An object no graph uses has no uses.
func ReadObjectUses(ctx context.Context, ws world.WorldState, objectKey string) ([]ObjectUse, error) {
	// Read each Flowgraph in the Space.
	graphKeys, err := world_types.ListObjectsWithType(ctx, ws, FlowgraphTypeID)
	if err != nil {
		return nil, err
	}
	var uses []ObjectUse
	for _, graphKey := range graphKeys {
		// Match each node's binding and placements.
		snapshot, err := ReadFlowgraph(ctx, ws, graphKey)
		if err != nil {
			return nil, err
		}
		for _, nodeID := range slices.Sorted(maps.Keys(snapshot.GetState().GetNodes())) {
			bound := snapshot.GetState().GetNodes()[nodeID].GetObjectKey() == objectKey
			placed := false
			for _, copied := range snapshot.GetPlacements()[nodeID].GetCopies() {
				placed = placed || copied.GetObjectKey() == objectKey
			}
			if bound || placed {
				uses = append(uses, ObjectUse{FlowgraphKey: graphKey, NodeID: nodeID, Placed: !bound})
			}
		}
	}
	slices.SortStableFunc(uses, func(a, b ObjectUse) int { return cmp.Compare(a.FlowgraphKey, b.FlowgraphKey) })
	return uses, nil
}
