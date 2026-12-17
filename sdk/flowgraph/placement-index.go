package s4wave_flowgraph

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

const (
	// WantsPlacementPredicate links a Flowgraph to PlacementIndexKey while a
	// node of it waits for placement and its copy count is not its replica
	// count: it has too few copies, or too many to trim. A Device claims from the
	// linked graphs alone, so a write to a graph with every node at its count
	// wakes no claim and costs no read.
	WantsPlacementPredicate = "<flowgraph/wants-placement>"

	// PlacementIndexKey is the target of every WantsPlacementPredicate edge. It
	// names the index and is no object: a graph lookup by its object reads
	// only the linked graphs, and a deleted graph drops its own edge with its
	// other quads.
	PlacementIndexKey = "flowgraph-index/wants-placement"
)

// WaitsForPlacement reports whether the node declares requirements and has no
// Step yet, so Devices may claim copies of it.
func (n *FlowgraphNode) WaitsForPlacement() bool {
	return n.GetRequirements() != nil && n.GetStep().SizeVT() == 0 && n.GetTypeId() != StepNodeTypeID
}

// WantsPlacement reports whether a node of state waits for placement while its
// copies in placements are not its replica count. A claim adds a copy to a node
// below its count, and trims one above it. A node at its count waits for no
// Device, except when the lease of a copy's owner expires: the claim pass
// finds that through the Worker leases instead, since no write marks it.
func WantsPlacement(state *Flowgraph, placements map[string]*FlowgraphPlacements) bool {
	for id, node := range state.GetNodes() {
		if !node.WaitsForPlacement() {
			continue
		}
		if len(placements[id].GetCopies()) != int(node.GetRequirements().ReplicaCount()) {
			return true
		}
	}
	return false
}

// PlacementIndexQuad constructs the edge that lists graphKey among the graphs
// that want a placement.
func PlacementIndexQuad(graphKey string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(graphKey, WantsPlacementPredicate, PlacementIndexKey, "")
}

// SetPlacementIndex adds or removes the graph's index edge in ws, to match
// whether state with placements wants a placement. The graph object must exist.
// It writes only when the edge differs, so a write that leaves the answer as it
// was adds nothing to the transaction.
// Call it in every transaction that changes a graph's nodes, requirements,
// replicas or placement edges.
func SetPlacementIndex(ctx context.Context, ws world.WorldState, graphKey string, state *Flowgraph, placements map[string]*FlowgraphPlacements) error {
	// Read whether the edge exists, so a write that changes nothing is not made.
	wants := WantsPlacement(state, placements)
	edge := PlacementIndexQuad(graphKey)
	edges, err := ws.LookupGraphQuads(ctx, edge, 1)
	if err != nil {
		return err
	}
	if (len(edges) != 0) == wants {
		return nil
	}

	// Bring the edge to the answer.
	if wants {
		return ws.SetGraphQuad(ctx, edge)
	}
	return ws.DeleteGraphQuad(ctx, edge)
}

// SyncPlacementIndex reads the graph and its placement edges from ws and
// brings the graph's index edge to match them. It does nothing for a graph
// that does not exist.
func SyncPlacementIndex(ctx context.Context, ws world.WorldState, graphKey string) error {
	// Read the stored body and placement edges only: no binding or revision.
	state, err := world.LookupObjectBody[Flowgraph](ctx, ws, graphKey)
	if errors.Is(err, world.ErrObjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	placements, err := ReadPlacements(ctx, ws, graphKey)
	if err != nil {
		return err
	}

	// Bring the edge to the answer.
	return SetPlacementIndex(ctx, ws, graphKey, state, placements)
}

// ReadPlacementCandidates lists the graphs that want a placement. It reads one
// edge per candidate, and no graph.
func ReadPlacementCandidates(ctx context.Context, ws world.WorldState) ([]string, error) {
	// Read the edges into the index key. The lookup takes no limit, since the
	// batch lookup requires one only over a remote World.
	edges, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", WantsPlacementPredicate, PlacementIndexKey, ""), 0)
	if err != nil {
		return nil, err
	}

	// Decode each edge's graph.
	keys := make([]string, 0, len(edges))
	for _, edge := range edges {
		key, err := world.GraphValueToKey(edge.GetSubject())
		if err != nil {
			return nil, errors.Wrap(err, "placement index edge subject")
		}
		keys = append(keys, key)
	}
	return keys, nil
}
