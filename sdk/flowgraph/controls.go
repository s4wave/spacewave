package s4wave_flowgraph

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// ControlPredicate links a Flowgraph to the Space object one of its nodes
// controls, labelled by node ID.
//
// A node runs on a Device when it is a standing node, not a Step, with a Device
// placement or requirements a Device may claim. Such a node bound to an object
// controls that object: no other node in any Flowgraph of the World may control
// it, and the node runs one copy. A node type whose work must have one
// admission point per Space, such as a service that takes custody of the
// Space's inputs, binds its node to an object it creates once per Space, so the
// World refuses a second placement of it on the graph mutation path, on every
// Device alike. An unplaced node, such as an event source, binds without
// controlling, and so does a node whose binding is a read, such as a Device
// following a release that many Devices follow.
//
// Deleting the controlled object or its Flowgraph deletes the edge and releases
// control.
const ControlPredicate = "<flowgraph/controls>"

// ControlQuad constructs the edge recording that the node nodeID of the
// Flowgraph at graphKey controls the object at objectKey.
func ControlQuad(graphKey, nodeID, objectKey string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(graphKey, ControlPredicate, objectKey, strconv.Quote(nodeID))
}

// LookupController returns the Flowgraph key and node ID controlling the object
// at objectKey, or empty strings when no node controls it.
func LookupController(ctx context.Context, ws world.WorldState, objectKey string) (string, string, error) {
	// Read the one edge that ends at the object.
	edges, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", ControlPredicate, objectKey, ""), 1)
	if err != nil || len(edges) == 0 {
		return "", "", err
	}

	// Decode the controlling Flowgraph and node.
	graphKey, err := world.GraphValueToKey(edges[0].GetSubject())
	if err != nil {
		return "", "", err
	}
	nodeID, err := strconv.Unquote(edges[0].GetLabel())
	if err != nil {
		return "", "", err
	}
	return graphKey, nodeID, nil
}

// ControlsObject reports whether node, placed at placements, controls its bound
// object.
func ControlsObject(node *FlowgraphNode, placements *FlowgraphPlacements) bool {
	if node.GetObjectKey() == "" || node.GetTypeId() == StepNodeTypeID || node.GetReads() {
		return false
	}
	if node.GetRequirements() != nil {
		return true
	}
	return slices.ContainsFunc(placements.GetCopies(), func(p *FlowgraphPlacement) bool {
		return p.GetKind() == FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE
	})
}

// graphControls returns the objects the snapshot's nodes control, mapped to the
// controlling node ID. The error reports two nodes controlling one object, or a
// controlling node that would run more than one copy. The map is complete
// either way.
func graphControls(snapshot *FlowgraphSnapshot) (map[string]string, error) {
	controls := make(map[string]string)
	var err error
	for _, id := range slices.Sorted(maps.Keys(snapshot.GetState().GetNodes())) {
		// Skip a node that does not run on a Device or binds no object.
		node := snapshot.GetState().GetNodes()[id]
		placements := snapshot.GetPlacements()[id]
		if !ControlsObject(node, placements) {
			continue
		}

		// A controlled object has one admission point: one node and one copy.
		if len(placements.GetCopies()) > 1 || node.GetRequirements().GetReplicas() > 1 {
			err = cmp.Or(err, errors.Errorf("node %q controls object %q and runs one copy", id, node.GetObjectKey()))
		}
		if other, ok := controls[node.GetObjectKey()]; ok {
			err = cmp.Or(err, errors.Errorf("nodes %q and %q both control object %q", other, id, node.GetObjectKey()))
			continue
		}
		controls[node.GetObjectKey()] = id
	}
	return controls, err
}

// Validate requires an independently addressed Flowgraph key.
func (o *SyncFlowgraphControlsOp) Validate() error {
	_, err := ParseFlowgraphObjectKey(o.GetObjectKey())
	return err
}

// ApplyWorldOp brings the control edges of the Flowgraph in line with its body
// and placements in ws. The edges are derived from ws alone, never from the
// author's view, so a replay that runs the op after another Device's commit
// refuses the control edge that Device took first.
func (o *SyncFlowgraphControlsOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	// Derive the control edges the graph's nodes take now.
	if err := o.Validate(); err != nil {
		return false, err
	}
	key := o.GetObjectKey()
	snapshot, err := ReadFlowgraph(ctx, ws, key)
	if err != nil {
		return false, err
	}
	controls, err := graphControls(snapshot)
	if err != nil {
		return false, err
	}

	// Release the edges no node takes any more first, so control moved within
	// the graph does not find its old edge.
	edges, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(key, ControlPredicate, "", ""), 0)
	if err != nil {
		return false, err
	}
	for _, edge := range edges {
		objectKey, err := world.GraphValueToKey(edge.GetObj())
		if err != nil {
			return false, err
		}
		nodeID, err := strconv.Unquote(edge.GetLabel())
		if err == nil && controls[objectKey] == nodeID {
			continue
		}
		if err := ws.DeleteGraphQuad(ctx, edge); err != nil {
			return false, err
		}
	}

	// Keep or take each control edge only while no other node controls the
	// object. A deleted and re-created object lost its edge, so a kept edge is
	// checked too.
	for objectKey, nodeID := range controls {
		graphKey, controller, err := LookupController(ctx, ws, objectKey)
		if err != nil {
			return false, err
		}
		switch {
		case graphKey == key && controller == nodeID:
			continue
		case graphKey != "":
			return false, errors.Errorf("node %q: object %q is controlled by node %q of Flowgraph %q", nodeID, objectKey, controller, graphKey)
		}
		if err := ws.SetGraphQuad(ctx, ControlQuad(key, nodeID, objectKey)); err != nil {
			return false, err
		}
	}
	return false, nil
}

// syncControls applies a SyncFlowgraphControlsOp to ws when previous or next
// controls an object, so an edit of a graph that controls nothing records no
// op.
func syncControls(ctx context.Context, ws world.WorldState, key string, previous, next *FlowgraphSnapshot) error {
	// A stored violation must not keep the edit that removes it from syncing.
	before, _ := graphControls(previous)
	after, _ := graphControls(next)
	if len(before) == 0 && len(after) == 0 {
		return nil
	}
	_, _, err := ws.ApplyWorldOp(ctx, &SyncFlowgraphControlsOp{ObjectKey: key}, "")
	return err
}

// CheckControl returns an error unless the node nodeID of the Flowgraph at
// graphKey, placed on a Device, controls its bound object in ws, binds none, or
// reads the object. A Device runs a controlling node only while the World
// identifies the node as the controller, so a node whose object was deleted and
// then taken by another node does not run beside that node.
func CheckControl(ctx context.Context, ws world.WorldState, graphKey, nodeID string, node *FlowgraphNode) error {
	// A placed standing node controls the object it binds, unless it reads it.
	if node.GetObjectKey() == "" || node.GetTypeId() == StepNodeTypeID || node.GetReads() {
		return nil
	}

	// Require the World's edge to reference this node.
	controllerGraph, controller, err := LookupController(ctx, ws, node.GetObjectKey())
	if err != nil {
		return err
	}
	if controllerGraph == graphKey && controller == nodeID {
		return nil
	}
	if controllerGraph == "" {
		return errors.Errorf("node does not control object %q; edit its Flowgraph to take control again", node.GetObjectKey())
	}
	return errors.Errorf("object %q is controlled by node %q of Flowgraph %q", node.GetObjectKey(), controller, controllerGraph)
}

// _ is a type assertion.
var _ world.Operation = (*SyncFlowgraphControlsOp)(nil)
