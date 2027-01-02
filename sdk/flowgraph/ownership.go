package s4wave_flowgraph

import (
	"cmp"
	"context"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/s4wave/spacewave/db/world"
)

const (
	// ParamOwner names the generic Flowgraph node parameter identifying who owns a node.
	ParamOwner = "flowgraph.owner"
	// ParamManagedBy names the managing workload or controller type of a managed node.
	ParamManagedBy = "flowgraph.managed-by"
	// ParamOwnerKey names the World object key of the managing resource.
	ParamOwnerKey = "flowgraph.owner-key"
	// ParamOwnerUID names the stable UID of the managing resource.
	ParamOwnerUID = "flowgraph.owner-uid"
	// OwnerUser marks a user-authored Flowgraph node or connection.
	OwnerUser = "user"
	// BrokenConnectionPredicate stores a user connection orphaned when a managed
	// node is removed or replaced, so callers see what needs repair without
	// silently retargeting the connection.
	BrokenConnectionPredicate = "<flowgraph/broken-connection>"
	// brokenConnectionKeyPrefix scopes broken-connection quad targets.
	brokenConnectionKeyPrefix = "flowgraph/broken-connection/"
	// brokenConnectionFieldCount is the exact number of URL-escaped fields per record.
	brokenConnectionFieldCount = 7
)

// NodeOwnership describes who owns a Flowgraph node and through which surface
// changes to that node must be routed.
type NodeOwnership struct {
	// NodeID is the graph-local Flowgraph node ID.
	NodeID string
	// Owner names the owning authority ("user" for user-authored nodes or the
	// managing controller name for managed nodes).
	Owner string
	// Managed is true when an external controller owns this node.
	Managed bool
	// ManagedBy names the managing resource type for managed nodes, or empty.
	ManagedBy string
	// OwnerObjectKey is the World key of the managing resource, or empty.
	OwnerObjectKey string
	// OwnerUID is the stable UID of the managing resource, or empty.
	OwnerUID string
	// EditableVia names the surface that accepts edits ("flowgraph" for user
	// nodes or the managing resource type for managed nodes).
	EditableVia string
}

// BrokenConnectionRecord captures a user-authored connection orphaned when a
// managed node was removed or replaced.
type BrokenConnectionRecord struct {
	// ConnectionID is the former graph connection ID.
	ConnectionID string
	// OutputNode is the removed or replaced source node ID.
	OutputNode string
	// OutputPort is the former source output port.
	OutputPort string
	// InputNode is the surviving target node ID (such as a user monitor).
	InputNode string
	// InputPort is the surviving target input port.
	InputPort string
	// Reason explains why the connection broke and needs explicit repair.
	Reason string
	// PreviousOwner is the owner name of the removed managed node.
	PreviousOwner string
}

// ConnectionInspection describes one live or broken connection on a Flowgraph,
// including who owns the cable, who owns each endpoint, whether it is an
// attached monitor, whether it survived, and whether it needs repair.
type ConnectionInspection struct {
	// ConnectionID is the graph-local connection ID.
	ConnectionID string
	// OutputNode is the source node ID.
	OutputNode string
	// OutputPort is the source output port name.
	OutputPort string
	// InputNode is the target node ID.
	InputNode string
	// InputPort is the target input port name.
	InputPort string
	// Owner names who owns the cable itself ("user" for user-authored wiring).
	Owner string
	// SourceOwner is the ownership of the source node.
	SourceOwner NodeOwnership
	// TargetOwner is the ownership of the target node.
	TargetOwner NodeOwnership
	// IsMonitor is true when a user node attaches to a managed node's exposed output.
	IsMonitor bool
	// Survives is true when both endpoints and ports remain valid on the graph.
	Survives bool
	// NeedsRepair is true when a managed endpoint or port vanished and the
	// user must explicitly rebind or remove the connection.
	NeedsRepair bool
	// RepairReason explains why NeedsRepair is true, or is empty when healthy.
	RepairReason string
	// Broken is true when this entry comes from a recorded orphaned connection.
	Broken bool
}

// ClassifyNodeOwnership returns the ownership metadata of one Flowgraph node.
// It recognizes both generic flowgraph.* ownership parameters and domain-scoped
// <domain>.owner / <domain>.managed-by / <domain>.owner-key / <domain>.owner-uid
// parameters stamped by plugin controllers.
func ClassifyNodeOwnership(nodeID string, node *FlowgraphNode) NodeOwnership {
	// Read explicit generic or controller-scoped ownership parameters.
	params := node.GetParameters()
	owner := lookupOwnershipParam(params, ParamOwner, ".owner")
	managedBy := lookupOwnershipParam(params, ParamManagedBy, ".managed-by")
	ownerKey := lookupOwnershipParam(params, ParamOwnerKey, ".owner-key")
	ownerUID := lookupOwnershipParam(params, ParamOwnerUID, ".owner-uid")

	// Treat any non-empty owner other than "user" as controller-managed.
	if owner != "" && owner != OwnerUser {
		managed := cmp.Or(managedBy, node.GetTypeId(), owner)
		return NodeOwnership{
			NodeID:         nodeID,
			Owner:          owner,
			Managed:        true,
			ManagedBy:      managed,
			OwnerObjectKey: cmp.Or(ownerKey, node.GetObjectKey()),
			OwnerUID:       ownerUID,
			EditableVia:    managed,
		}
	}
	return NodeOwnership{
		NodeID:      nodeID,
		Owner:       OwnerUser,
		Managed:     false,
		EditableVia: FlowgraphTypeID,
	}
}

// lookupOwnershipParam returns the exact parameter value when present, or the
// first matching suffix parameter in deterministic key order.
func lookupOwnershipParam(params map[string]string, exact, suffix string) string {
	if v := params[exact]; v != "" {
		return v
	}
	for _, key := range slices.Sorted(maps.Keys(params)) {
		if strings.HasSuffix(key, suffix) && params[key] != "" {
			return params[key]
		}
	}
	return ""
}

// InspectFlowgraphConnections inspects all live connections in snapshot and any
// broken connections recorded in ws for graphKey, reporting ownership, monitor
// status, survival, and explicit repair needs.
func InspectFlowgraphConnections(ctx context.Context, ws world.WorldState, graphKey string, snapshot *FlowgraphSnapshot) ([]ConnectionInspection, error) {
	// Inspect every live connection on the graph in sorted ID order.
	state := snapshot.GetState()
	nodes := state.GetNodes()
	bindings := snapshot.GetBindings()
	var results []ConnectionInspection
	for _, id := range slices.Sorted(maps.Keys(state.GetConnections())) {
		conn := state.GetConnections()[id]
		srcNode := nodes[conn.GetOutputNode()]
		dstNode := nodes[conn.GetInputNode()]
		srcOwner := ClassifyNodeOwnership(conn.GetOutputNode(), srcNode)
		dstOwner := ClassifyNodeOwnership(conn.GetInputNode(), dstNode)
		isMonitor := srcOwner.Managed && !dstOwner.Managed

		// Check whether both endpoints and declared ports still exist.
		needsRepair, reason := false, ""
		switch {
		case srcNode == nil:
			needsRepair, reason = true, "source node "+conn.GetOutputNode()+" was removed"
		case dstNode == nil:
			needsRepair, reason = true, "target node "+conn.GetInputNode()+" was removed"
		case findNodePort(state, bindings, conn.GetOutputNode(), conn.GetOutputPort()) == nil:
			needsRepair, reason = true, "source port "+conn.GetOutputNode()+"."+conn.GetOutputPort()+" is no longer declared"
		case findNodePort(state, bindings, conn.GetInputNode(), conn.GetInputPort()) == nil:
			needsRepair, reason = true, "target port "+conn.GetInputNode()+"."+conn.GetInputPort()+" is no longer declared"
		}

		results = append(results, ConnectionInspection{
			ConnectionID: id,
			OutputNode:   conn.GetOutputNode(),
			OutputPort:   conn.GetOutputPort(),
			InputNode:    conn.GetInputNode(),
			InputPort:    conn.GetInputPort(),
			Owner:        OwnerUser,
			SourceOwner:  srcOwner,
			TargetOwner:  dstOwner,
			IsMonitor:    isMonitor,
			Survives:     !needsRepair,
			NeedsRepair:  needsRepair,
			RepairReason: reason,
			Broken:       false,
		})
	}

	// Append recorded orphaned connections stored as broken-connection quads.
	if ws != nil && graphKey != "" {
		broken, err := ReadBrokenConnections(ctx, ws, graphKey)
		if err != nil {
			return nil, err
		}
		for _, rec := range broken {
			dstNode := nodes[rec.InputNode]
			dstOwner := ClassifyNodeOwnership(rec.InputNode, dstNode)
			srcOwner := NodeOwnership{
				NodeID:      rec.OutputNode,
				Owner:       cmp.Or(rec.PreviousOwner, "controller"),
				Managed:     true,
				EditableVia: cmp.Or(rec.PreviousOwner, "controller"),
			}
			results = append(results, ConnectionInspection{
				ConnectionID: rec.ConnectionID,
				OutputNode:   rec.OutputNode,
				OutputPort:   rec.OutputPort,
				InputNode:    rec.InputNode,
				InputPort:    rec.InputPort,
				Owner:        OwnerUser,
				SourceOwner:  srcOwner,
				TargetOwner:  dstOwner,
				IsMonitor:    !dstOwner.Managed,
				Survives:     false,
				NeedsRepair:  true,
				RepairReason: cmp.Or(rec.Reason, "source node "+rec.OutputNode+" was replaced; repair required"),
				Broken:       true,
			})
		}
	}
	return results, nil
}

// ReadBrokenConnections returns every orphaned connection recorded on graphKey
// under BrokenConnectionPredicate.
func ReadBrokenConnections(ctx context.Context, ws world.WorldState, graphKey string) ([]BrokenConnectionRecord, error) {
	// Query broken-connection quads for graphKey via the subject+predicate index.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(graphKey, BrokenConnectionPredicate, "", ""), 0)
	if err != nil {
		if isRestrictedOrMissing(ctx, err) {
			return nil, nil
		}
		return nil, err
	}

	// Decode every broken-connection quad label in deterministic order.
	var records []BrokenConnectionRecord
	for _, quad := range quads {
		rec, ok := decodeBrokenConnectionLabel(quad.GetLabel())
		if !ok {
			continue
		}
		records = append(records, rec)
	}
	slices.SortStableFunc(records, func(a, b BrokenConnectionRecord) int {
		return cmp.Compare(a.ConnectionID, b.ConnectionID)
	})
	return records, nil
}

// RecordBrokenConnection writes one orphaned connection quad on graphKey inside
// the caller's write transaction, replacing any earlier entry for the same ID.
func RecordBrokenConnection(ctx context.Context, ws world.WorldState, graphKey string, rec BrokenConnectionRecord) error {
	// Remove any prior record for this connection ID before inserting the new one.
	connObjKey := brokenConnectionKeyPrefix + cmp.Or(rec.ConnectionID, rec.InputNode)
	prior, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(graphKey, BrokenConnectionPredicate, connObjKey, ""), 0)
	if err != nil {
		return err
	}
	for _, old := range prior {
		if err := ws.DeleteGraphQuad(ctx, old); err != nil {
			return err
		}
	}

	// Encode fields as URL-escaped "&"-joined values inside a Go-quoted N-Quad label.
	quad := world.NewGraphQuadWithKeys(graphKey, BrokenConnectionPredicate, connObjKey, encodeBrokenConnectionLabel(rec))
	return ws.SetGraphQuad(ctx, quad)
}

// ClearBrokenConnectionsForInput deletes any broken-connection quad targeting
// (inputNode, inputPort) on graphKey when a user repairs or removes the link.
func ClearBrokenConnectionsForInput(ctx context.Context, ws world.WorldState, graphKey, inputNode, inputPort string) error {
	// Scan only graphKey's broken-connection quads via the indexed predicate lookup.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(graphKey, BrokenConnectionPredicate, "", ""), 0)
	if err != nil {
		return err
	}
	for _, quad := range quads {
		rec, ok := decodeBrokenConnectionLabel(quad.GetLabel())
		if !ok {
			continue
		}
		if rec.InputNode == inputNode && (inputPort == "" || rec.InputPort == inputPort) {
			if err := ws.DeleteGraphQuad(ctx, quad); err != nil {
				return err
			}
		}
	}
	return nil
}

// encodeBrokenConnectionLabel encodes rec as a single Go-quoted Cayley quad
// label with URL-escaped fields joined by "&" so N-Quad parsing preserves it.
func encodeBrokenConnectionLabel(rec BrokenConnectionRecord) string {
	fields := []string{
		url.QueryEscape(rec.ConnectionID),
		url.QueryEscape(rec.OutputNode),
		url.QueryEscape(rec.OutputPort),
		url.QueryEscape(rec.InputNode),
		url.QueryEscape(rec.InputPort),
		url.QueryEscape(rec.Reason),
		url.QueryEscape(rec.PreviousOwner),
	}
	return strconv.Quote(strings.Join(fields, "&"))
}

// decodeBrokenConnectionLabel decodes a Go-quoted URL-escaped broken-connection
// quad label back into a BrokenConnectionRecord.
func decodeBrokenConnectionLabel(label string) (BrokenConnectionRecord, bool) {
	// Unquote the N-Quad string literal and split the fixed field list.
	unquoted, err := strconv.Unquote(label)
	if err != nil {
		return BrokenConnectionRecord{}, false
	}
	parts := strings.Split(unquoted, "&")
	if len(parts) != brokenConnectionFieldCount {
		return BrokenConnectionRecord{}, false
	}
	decoded := make([]string, brokenConnectionFieldCount)
	for i, part := range parts {
		val, err := url.QueryUnescape(part)
		if err != nil {
			return BrokenConnectionRecord{}, false
		}
		decoded[i] = val
	}
	return BrokenConnectionRecord{
		ConnectionID:  decoded[0],
		OutputNode:    decoded[1],
		OutputPort:    decoded[2],
		InputNode:     decoded[3],
		InputPort:     decoded[4],
		Reason:        decoded[5],
		PreviousOwner: decoded[6],
	}, true
}

// inputPortKey identifies a single (inputNode, inputPort) target for clearing
// broken-connection quads in one pass.
type inputPortKey struct {
	// node is the target Flowgraph node ID.
	node string
	// port is the target input port name.
	port string
}

// syncBrokenConnections records orphaned user connections when a managed node
// is removed and clears broken-connection records once their target input is
// explicitly repaired or removed.
func syncBrokenConnections(
	ctx context.Context,
	ws world.WorldState,
	graphKey string,
	previous, next *FlowgraphSnapshot,
	request *UpdateFlowgraphRequest,
) error {
	// Skip when no update request removes nodes or sets connections.
	if request == nil || (len(request.GetRemoveNodeIds()) == 0 && len(request.GetSetConnections()) == 0) {
		return nil
	}
	prevNodes := previous.GetState().GetNodes()
	nextNodes := next.GetState().GetNodes()
	prevConns := previous.GetState().GetConnections()

	// Partition removed nodes into managed sources and user targets.
	var removedManaged map[string]NodeOwnership
	var clearAllInputs map[string]struct{}
	for _, removedID := range request.GetRemoveNodeIds() {
		ownership := ClassifyNodeOwnership(removedID, prevNodes[removedID])
		if !ownership.Managed {
			if clearAllInputs == nil {
				clearAllInputs = make(map[string]struct{})
			}
			clearAllInputs[removedID] = struct{}{}
			continue
		}
		if removedManaged == nil {
			removedManaged = make(map[string]NodeOwnership)
		}
		removedManaged[removedID] = ownership
	}

	// Record user connections whose managed source was removed in one sorted pass.
	if len(removedManaged) > 0 && len(prevConns) > 0 {
		for _, connID := range slices.Sorted(maps.Keys(prevConns)) {
			conn := prevConns[connID]
			ownership, ok := removedManaged[conn.GetOutputNode()]
			if !ok {
				continue
			}
			targetNode := nextNodes[conn.GetInputNode()]
			if targetNode == nil || ClassifyNodeOwnership(conn.GetInputNode(), targetNode).Managed {
				continue
			}
			reason := "managed node " + conn.GetOutputNode() + " (" + ownership.Owner +
				") was removed or replaced; rebind " + conn.GetInputNode() + "." + conn.GetInputPort() + " explicitly"
			rec := BrokenConnectionRecord{
				ConnectionID:  connID,
				OutputNode:    conn.GetOutputNode(),
				OutputPort:    conn.GetOutputPort(),
				InputNode:     conn.GetInputNode(),
				InputPort:     conn.GetInputPort(),
				Reason:        reason,
				PreviousOwner: ownership.Owner,
			}
			if err := RecordBrokenConnection(ctx, ws, graphKey, rec); err != nil {
				return err
			}
		}
	}

	// Clear broken-connection quads for removed user nodes and rewired inputs in one scan.
	var clearPorts map[inputPortKey]struct{}
	for _, conn := range request.GetSetConnections() {
		if clearPorts == nil {
			clearPorts = make(map[inputPortKey]struct{}, len(request.GetSetConnections()))
		}
		clearPorts[inputPortKey{node: conn.GetInputNode(), port: conn.GetInputPort()}] = struct{}{}
	}
	if len(clearAllInputs) == 0 && len(clearPorts) == 0 {
		return nil
	}
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(graphKey, BrokenConnectionPredicate, "", ""), 0)
	if err != nil {
		return err
	}
	for _, quad := range quads {
		rec, ok := decodeBrokenConnectionLabel(quad.GetLabel())
		if !ok {
			continue
		}
		_, clearNode := clearAllInputs[rec.InputNode]
		_, clearPort := clearPorts[inputPortKey{node: rec.InputNode, port: rec.InputPort}]
		if clearNode || clearPort {
			if err := ws.DeleteGraphQuad(ctx, quad); err != nil {
				return err
			}
		}
	}
	return nil
}
