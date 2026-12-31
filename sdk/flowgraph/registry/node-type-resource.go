package flowgraph_registry

import (
	"context"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	controller_exec "github.com/aperturerobotics/controllerbus/controller/exec"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeResource serves one plugin node type's compiler and controllers.
type NodeTypeResource struct {
	// b is the plugin's bus, which holds the factories for the plugin config IDs.
	b bus.Bus
	// metadata is the declaration registered for this node type.
	metadata *NodeType
	// nodeType implements compilation inside the plugin.
	nodeType s4wave_flowgraph.FlowgraphNodeType
}

// NewNodeTypeResource constructs the Resource for the node type metadata
// declares, running its plugin config IDs on b.
func NewNodeTypeResource(b bus.Bus, metadata *NodeType, nodeType s4wave_flowgraph.FlowgraphNodeType) *NodeTypeResource {
	return &NodeTypeResource{b: b, metadata: metadata.CloneVT(), nodeType: nodeType}
}

// Compile encodes the plugin's configs without assigning Device keys or revisions.
func (r *NodeTypeResource) Compile(ctx context.Context, req *CompileRequest) (*CompileResponse, error) {
	// Keep the granted compiler restricted to its declared node type.
	if req.GetNode().GetTypeId() != r.metadata.GetTypeId() {
		return nil, errors.New("node type does not match compiler")
	}
	compiled, err := r.nodeType.Compile(ctx, req.PlacedNode())
	if err != nil {
		return nil, err
	}

	// Use ControllerBus's binary config encoding for the language boundary.
	entries := make(map[string]*configset_proto.ControllerConfig, len(compiled))
	for name, conf := range compiled {
		encoded, err := configset_proto.NewControllerConfig(configset.NewControllerConfig(0, conf), false)
		if err != nil {
			return nil, err
		}
		entries[name] = encoded
	}
	return &CompileResponse{Entries: entries}, nil
}

// ExecController runs one declared plugin config on the plugin's bus and
// streams the selected controller's status. A replacement requires a new call.
func (r *NodeTypeResource) ExecController(req *ExecControllerRequest, strm SRPCNodeTypeResourceService_ExecControllerStream) error {
	// Decode only a config granted to this registration.
	ctx := strm.Context()
	encoded := req.GetConfig()
	if !slices.Contains(r.metadata.GetPluginConfigIds(), encoded.GetId()) {
		return errors.Errorf("config ID %q is not a plugin config of this node type", encoded.GetId())
	}
	resolved, err := encoded.Resolve(ctx, r.b)
	if err != nil {
		return err
	}

	// Use the loader's removal callback to fence the selected controller even
	// if it is replaced before a blocked status send can finish.
	lifetime, end := context.WithCancel(ctx)
	defer end()
	ctrl, _, ref, err := loader.WaitExecControllerRunning(lifetime, r.b, resolver.NewLoadControllerWithConfig(resolved.GetConfig()), end)
	if err != nil {
		return err
	}

	// Release the loader on cancellation or removal even during a blocked send.
	// The handler and callback share one release, which the handler joins.
	release := sync.OnceFunc(ref.Release)
	stopRelease := context.AfterFunc(lifetime, release)
	defer release()
	defer stopRelease()

	// Follow only the selected instance, never the loader's subsequent values.
	return streamPluginNodeStatus(ctx, lifetime, ctrl, strm)
}

// streamPluginNodeStatus sends changed snapshots of ctrl until its lifetime
// ends. An in-flight send can finish, but no replacement is read on this call.
func streamPluginNodeStatus(ctx, lifetime context.Context, ctrl controller.Controller, strm SRPCNodeTypeResourceService_ExecControllerStream) error {
	// A controller without custom status still reports that it is running.
	status, _ := ctrl.(s4wave_flowgraph.FlowgraphNodeStatus)
	var last *ExecControllerResponse
	for lifetime.Err() == nil {
		// Read the snapshot and its next wake together, without holding a lock during Send.
		next := &ExecControllerResponse{Status: controller_exec.ControllerStatus_ControllerStatus_RUNNING}
		var changed <-chan struct{}
		if status != nil {
			next.NodeState, next.NodeDetail, changed = status.GetNodeStatus()
		}
		if lifetime.Err() != nil {
			break
		}
		if !next.EqualVT(last) {
			if err := strm.Send(next); err != nil {
				return err
			}
			last = next
		}

		// Wait only for this controller's status or removal.
		select {
		case <-lifetime.Done():
		case <-changed:
		}
	}

	// Complete the RPC with a terminal result, not another running snapshot.
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("plugin controller stopped running")
}

// NewCompileRequest copies a placement into its RPC representation.
func NewCompileRequest(node *s4wave_flowgraph.PlacedFlowgraphNode) *CompileRequest {
	// Copy the placement and all remote connection identities.
	req := &CompileRequest{
		FlowgraphKey:    node.FlowgraphKey,
		NodeId:          node.NodeID,
		Node:            node.Node.CloneVT(),
		DeviceObjectKey: node.DeviceKey,
		DevicePeerId:    node.DevicePeerID,
		EngineId:        node.EngineID,
		SpaceId:         node.SpaceID,
		LaunchApproval:  node.LaunchApproval.CloneVT(),
		Connections:     make([]*PlacedConnection, len(node.Connections)),
	}
	for i, conn := range node.Connections {
		req.Connections[i] = &PlacedConnection{
			Id:                 conn.ID,
			Connection:         conn.Connection.CloneVT(),
			RemoteDevicePeerId: conn.RemoteDevicePeerID,
		}
	}
	return req
}

// PlacedNode copies the RPC context into the compiler's local interface.
func (r *CompileRequest) PlacedNode() *s4wave_flowgraph.PlacedFlowgraphNode {
	// Restore the node and all remote connection identities.
	node := &s4wave_flowgraph.PlacedFlowgraphNode{
		FlowgraphKey:   r.GetFlowgraphKey(),
		NodeID:         r.GetNodeId(),
		Node:           r.GetNode().CloneVT(),
		DeviceKey:      r.GetDeviceObjectKey(),
		DevicePeerID:   r.GetDevicePeerId(),
		EngineID:       r.GetEngineId(),
		SpaceID:        r.GetSpaceId(),
		LaunchApproval: r.GetLaunchApproval().CloneVT(),
		Connections:    make([]*s4wave_flowgraph.PlacedFlowgraphConnection, len(r.GetConnections())),
	}
	for i, conn := range r.GetConnections() {
		node.Connections[i] = &s4wave_flowgraph.PlacedFlowgraphConnection{
			ID:                 conn.GetId(),
			Connection:         conn.GetConnection().CloneVT(),
			RemoteDevicePeerID: conn.GetRemoteDevicePeerId(),
		}
	}
	return node
}

// ServeRpc serves only declared services, routing each call to its port on the plugin bus.
func (r *NodeTypeResource) ServeRpc(strm SRPCNodeTypeResourceService_ServeRpcStream) error {
	return rpcstream.HandleRpcStream(strm, func(ctx context.Context, serverID string, released func()) (srpc.Invoker, func(), error) {
		return &portInvoker{invoker: bifrost_rpc.NewInvoker(r.b, serverID, true), services: r.metadata.GetPluginServiceIds()}, nil, nil
	})
}

// _ is a type assertion.
var _ SRPCNodeTypeResourceServiceServer = (*NodeTypeResource)(nil)
