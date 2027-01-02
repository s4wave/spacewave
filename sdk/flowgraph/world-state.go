package s4wave_flowgraph

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// ReadFlowgraph reads a graph's body, placement edges, and object revision.
// Call with a transaction to keep the body and edges in one snapshot.
func ReadFlowgraph(ctx context.Context, ws world.WorldState, key string) (*FlowgraphSnapshot, error) {
	// Retain the object while decoding its body and revision.
	obj, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, world.ErrObjectNotFound
	}
	state, err := s4wave_world.ReadWorldBlock[Flowgraph](ctx, obj)
	if err != nil {
		return nil, err
	}
	if state == nil {
		state = &Flowgraph{}
	}

	// Read the placement edges and the revision from the same World state.
	placements, err := ReadPlacements(ctx, ws, key)
	if err != nil {
		return nil, err
	}
	_, revision, err := obj.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}
	return &FlowgraphSnapshot{State: state, Placements: placements, Revision: revision}, nil
}

// ReadFlowgraphRun reads a run's body and the object revision it was read at.
func ReadFlowgraphRun(ctx context.Context, ws world.WorldState, key string) (*FlowgraphRun, uint64, error) {
	// Retain the object while decoding the body of one root reference.
	obj, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, 0, err
	}
	if !found {
		return nil, 0, world.ErrObjectNotFound
	}

	// Decode the run at the same revision the reference reports.
	ref, rev, err := obj.GetRootRef(ctx)
	if err != nil {
		return nil, 0, err
	}
	var run *FlowgraphRun
	_, err = world.AccessObject(ctx, obj.AccessWorldState, ref, func(cursor *block.Cursor) error {
		var err error
		run, err = UnmarshalFlowgraphRun(ctx, cursor)
		return err
	})
	if err == nil && run == nil {
		err = errors.New("flowgraph run object is empty")
	}
	return run, rev, err
}

// UpdateFlowgraph changes the body and placement graph in the caller's
// transaction. The caller commits on success or discards the transaction on
// error. ws must be one transaction: the edit writes placement edges before the
// body, so a World state that commits each write on its own publishes a
// placement before the node it places. UpdateFlowgraph has no object type
// registry, so a bound node offers its authored ports only.
func UpdateFlowgraph(ctx context.Context, ws world.WorldState, key string, request *UpdateFlowgraphRequest) (*FlowgraphSnapshot, error) {
	return UpdateBoundFlowgraph(ctx, ws, nil, "", key, request)
}

// ApplyFlowgraphEdit simulates request against previous in memory and validates
// all node types, bindings, connections, and placements without mutating World
// state. A request whose expected_revision differs from previous.Revision
// returns a *StaleRevisionError carrying previous with bindings populated.
func ApplyFlowgraphEdit(
	ctx context.Context,
	ws world.WorldState,
	b bus.Bus,
	engineID string,
	previous *FlowgraphSnapshot,
	request *UpdateFlowgraphRequest,
) (*FlowgraphSnapshot, error) {
	// Refuse an edit composed against another revision before mutating a copy.
	if expected := request.GetExpectedRevision(); expected != 0 && expected != previous.GetRevision() {
		current := previous.CloneVT()
		var err error
		current.Bindings, err = ReadBindings(ctx, ws, b, engineID, current.GetState())
		if err != nil {
			return nil, err
		}
		return nil, &StaleRevisionError{Expected: expected, Current: current}
	}

	// Clone previous so the caller's live snapshot stays untouched.
	next := previous.CloneVT()
	if next.State == nil {
		next.State = &Flowgraph{}
	}
	state := next.GetState()
	if state.Nodes == nil {
		state.Nodes = make(map[string]*FlowgraphNode)
	}
	if state.Connections == nil {
		state.Connections = make(map[string]*FlowgraphConnection)
	}
	if next.Placements == nil {
		next.Placements = make(map[string]*FlowgraphPlacements)
	}
	if request == nil {
		bindings, err := ReadBindings(ctx, ws, b, engineID, state)
		if err != nil {
			return nil, err
		}
		next.Bindings = bindings
		return next, nil
	}

	// Apply graph metadata and trial revision state updates.
	if request.Name != nil {
		state.Name = request.GetName()
	}
	if request.GetClearTrial() {
		state.Trial = nil
	} else if trial := request.GetSetTrial(); trial.SizeVT() != 0 {
		state.Trial = trial.CloneVT()
	}

	// Apply node edits and remove every connection incident to a deleted node in one pass.
	for id, node := range request.GetSetNodes() {
		if node.GetTypeId() != "" && node.GetTypeId() != state.Nodes[id].GetTypeId() {
			if err := validateNodeTypeID(node.GetTypeId()); err != nil {
				return nil, errors.Wrapf(err, "node %q", id)
			}
		}
		state.Nodes[id] = node.CloneVT()
	}
	if removeIDs := request.GetRemoveNodeIds(); len(removeIDs) > 0 {
		removed := make(map[string]struct{}, len(removeIDs))
		for _, id := range removeIDs {
			delete(state.Nodes, id)
			delete(next.Placements, id)
			removed[id] = struct{}{}
		}
		for connectionID, connection := range state.Connections {
			if _, ok := removed[connection.GetInputNode()]; ok {
				delete(state.Connections, connectionID)
				continue
			}
			if _, ok := removed[connection.GetOutputNode()]; ok {
				delete(state.Connections, connectionID)
			}
		}
	}

	// Apply connection edits and validate the resulting bound graph.
	for id, connection := range request.GetSetConnections() {
		state.Connections[id] = connection.CloneVT()
	}
	for _, id := range request.GetRemoveConnectionIds() {
		delete(state.Connections, id)
	}
	bindings, err := ReadBindings(ctx, ws, b, engineID, state)
	if err != nil {
		return nil, err
	}
	if err := state.ValidateBound(bindings, previous.GetState()); err != nil {
		return nil, err
	}
	next.Bindings = bindings

	// Apply placement edits and drop unpinned placements whose requirements changed.
	for id, placement := range request.GetSetPlacements() {
		next.Placements[id] = placement.CloneVT()
		next.Placements[id].Normalize()
		if len(next.Placements[id].GetCopies()) == 0 {
			delete(next.Placements, id)
		}
	}
	for _, id := range request.GetRemovePlacementNodeIds() {
		delete(next.Placements, id)
	}
	for id, node := range state.Nodes {
		if requirementsChanged(previous.GetState().GetNodes()[id].GetRequirements(), node.GetRequirements()) {
			if _, set := request.GetSetPlacements()[id]; !set {
				delete(next.Placements, id)
			}
		}
	}

	// Validate the placements that remain after requirements and pin edits.
	for id, group := range next.Placements {
		node, found := state.Nodes[id]
		if !found {
			return nil, errors.Errorf("placement refers to missing node %q", id)
		}
		if len(group.GetCopies()) > 1 && node.GetRequirements() == nil {
			return nil, errors.Errorf("node %q needs requirements for multiple placements", id)
		}
		for _, placement := range group.GetCopies() {
			if err := ValidatePlacement(ctx, ws, node, placement); err != nil {
				return nil, errors.Wrapf(err, "node %q", id)
			}
		}
	}
	return next, nil
}

// requirementsChanged reports whether a node's non-replica resource request changed.
func requirementsChanged(prev, next *FlowgraphRequirements) bool {
	// Skip nodes that previously declared no resource requirements.
	if prev == nil {
		return false
	}

	// Compare clones with replica counts cleared so replica-only edits keep grants.
	oldReq := prev.CloneVT()
	oldReq.Replicas = 0
	newReq := next.CloneVT()
	if newReq != nil {
		newReq.Replicas = 0
	}
	return !newReq.EqualVT(oldReq)
}

// UpdateBoundFlowgraph changes the graph as UpdateFlowgraph does, and checks
// connections to a node bound to an object against the ports the object's type
// declares on b, scoped to engineID. The returned snapshot carries the bindings
// read from the same transaction. A request whose expected revision is not the
// graph's returns a *StaleRevisionError with the current graph. A node set to a
// type nothing can supply is refused, unless the node already had that type.
func UpdateBoundFlowgraph(ctx context.Context, ws world.WorldState, b bus.Bus, engineID, key string, request *UpdateFlowgraphRequest) (*FlowgraphSnapshot, error) {
	// Read the latest authored state and validate the edit before writing.
	previous, err := ReadFlowgraph(ctx, ws, key)
	if err != nil {
		return nil, err
	}
	next, err := ApplyFlowgraphEdit(ctx, ws, b, engineID, previous, request)
	if err != nil {
		return nil, err
	}
	state := next.GetState()

	// Release capacity grants for nodes whose non-replica requirements changed.
	for id, node := range state.Nodes {
		if !requirementsChanged(previous.GetState().GetNodes()[id].GetRequirements(), node.GetRequirements()) {
			continue
		}
		for _, placement := range previous.GetPlacements()[id].GetCopies() {
			if err := ReleaseNodeCapacity(ctx, ws, key, id, placement.GetObjectKey()); err != nil {
				return nil, err
			}
		}
	}

	// Remove replaced or deleted placement edges.
	var placed bool
	for id, group := range previous.GetPlacements() {
		for _, placement := range group.without(next.Placements[id]) {
			// Release the departing copy's grant with its edge.
			edge, err := PlacementQuad(key, id, placement)
			if err != nil {
				return nil, err
			}
			if err := ReleaseNodeCapacity(ctx, ws, key, id, placement.GetObjectKey()); err != nil {
				return nil, err
			}
			if err := ws.DeleteGraphQuad(ctx, edge); err != nil {
				return nil, err
			}
			placed = true
		}
	}

	// Add new placement edges in the same transaction as the authored body.
	for id, group := range next.GetPlacements() {
		for _, placement := range group.without(previous.Placements[id]) {
			// Publish the new destination in the authored edit.
			edge, err := PlacementQuad(key, id, placement)
			if err != nil {
				return nil, err
			}
			if err := ws.SetGraphQuad(ctx, edge); err != nil {
				return nil, err
			}
			placed = true
		}
	}

	// Write the object after its placement edges, so its World change
	// closes this edit's placements in the changelog. A placement-only edit
	// leaves the body as it was, so the edit marks the object with a
	// revision change instead.
	obj, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, world.ErrObjectNotFound
	}
	switch {
	case !state.EqualVT(previous.GetState()):
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(state, true)
			return nil
		})
	case placed:
		_, err = obj.IncrementRev(ctx)
	}
	if err != nil {
		return nil, err
	}

	// Keep the graph's placement index edge in step with its nodes and
	// placements, in the transaction that changes them.
	if err := SetPlacementIndex(ctx, ws, key, state, next.Placements); err != nil {
		return nil, err
	}

	// Sync the hold edges through a World op after the body and placements
	// are written, since the op reads them from the World it applies to.
	if err := syncControls(ctx, ws, key, previous, next); err != nil {
		return nil, err
	}

	// Record orphaned user connections when managed nodes are removed and clear
	// broken-connection records once their target input is repaired or removed.
	if err := syncBrokenConnections(ctx, ws, key, previous, next, request); err != nil {
		return nil, err
	}

	// Read back the transaction-local revision.
	_, next.Revision, err = obj.GetRootRef(ctx)
	return next, err
}
