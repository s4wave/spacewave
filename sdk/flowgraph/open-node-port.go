package s4wave_flowgraph

import (
	"context"
	"strings"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// OpenNodePort returns an RPC client for a node's stream port in the granted graph.
// Each call reads the primary placement again and lasts until its calling context ends.
func OpenNodePort(graph SRPCFlowgraphResourceServiceClient, nodeID, port string) (srpc.Client, error) {
	if err := validateNodePortSegments(nodeID, port); err != nil {
		return nil, err
	}
	return rpcstream.NewRpcStreamClient(graph.OpenNodePort, nodeID+"/"+port, true), nil
}

// OpenNodePortOnDevice returns an RPC client targeting one specific placed
// Device copy of a node's stream port in the granted graph.
func OpenNodePortOnDevice(graph SRPCFlowgraphResourceServiceClient, nodeID, port, deviceKey string) (srpc.Client, error) {
	if err := validateNodePortSegments(nodeID, port); err != nil {
		return nil, err
	}
	if err := validateTargetDeviceKey(deviceKey); err != nil {
		return nil, err
	}
	return rpcstream.NewRpcStreamClient(graph.OpenNodePort, nodeID+"/"+port+"/"+deviceKey, true), nil
}

// OpenNodePort resolves one node's port and carries its SRPC bytes to the plugin.
func (r *FlowgraphResource) OpenNodePort(strm SRPCFlowgraphResourceService_OpenNodePortStream) error {
	return rpcstream.HandleRpcStream(strm, func(ctx context.Context, route string, released func()) (srpc.Invoker, func(), error) {
		// Parse the endpoint and optional target Device within this mounted graph.
		nodeID, port, targetDeviceKey, err := parseNodePortRoute(route)
		if err != nil {
			return nil, nil, err
		}
		protocolID, err := NodePortProtocolID(r.key, nodeID, port)
		if err != nil {
			return nil, nil, err
		}

		// Read the granted placement before acquiring a network stream.
		target, err := r.nodePortPeer(ctx, nodeID, port, targetDeviceKey)
		if err != nil {
			return nil, nil, err
		}

		// Bind stream ownership to the granting Session, never a plugin-selected peer.
		if r.bus == nil || r.sessionPeerID == "" {
			return nil, nil, errors.New("Flowgraph port requires a granting Session")
		}
		session, releaseSession, err := transport.ResolveSessionTransport(ctx, r.bus, r.sessionPeerID, released)
		if err != nil {
			return nil, nil, err
		}
		if session == nil {
			releaseSession()
			return nil, nil, errors.New("Flowgraph port requires a running Session transport")
		}

		// Fail closed when targeting an explicit remote Device copy that is offline.
		if targetDeviceKey != "" && target != session.GetPeerID() {
			if _, linked := session.PeerPath(target); !linked {
				releaseSession()
				return nil, nil, errors.New("target Device is offline")
			}
		}

		// Borrow the live bus before exposing the port, releasing a stopped Session.
		child := session.GetChildBus()
		if child == nil {
			releaseSession()
			return nil, nil, errors.New("Session transport stopped")
		}

		// Let the existing SRPC stream client own packet framing and link references.
		client := srpc.NewClient(stream_srpc.NewOpenStreamFunc(child, protocolID, session.GetPeerID(), target, 0))
		return srpc.NewClientInvoker(client), releaseSession, nil
	})
}

// nodePortPeer reads the peer of the Device serving a node's stream port in
// one granted snapshot.
func (r *FlowgraphResource) nodePortPeer(ctx context.Context, nodeID, port, targetDeviceKey string) (peer.ID, error) {
	_, device, err := r.nodePortDevice(ctx, nodeID, port, targetDeviceKey, "stream", func(p *FlowgraphPort) bool {
		return p.GetTypeId() == "stream"
	})
	if err != nil {
		return "", err
	}
	return peer.IDB58Decode(device.GetPeerId())
}

// nodePortDevice reads, in one granted snapshot, the key and body of the
// Device a node is placed on. When targetDeviceKey is empty it selects the
// canonical primary placement; when set it requires an exact placed Device copy.
// The node must have the named port and accepts must admit it; a refusal names
// the port as a kind port.
func (r *FlowgraphResource) nodePortDevice(
	ctx context.Context,
	nodeID, port, targetDeviceKey, kind string,
	accepts func(*FlowgraphPort) bool,
) (string, *s4wave_device.Device, error) {
	// Reject malformed target Device keys before opening a snapshot.
	if targetDeviceKey != "" {
		if err := validateTargetDeviceKey(targetDeviceKey); err != nil {
			return "", nil, err
		}
	}

	// Read this graph and only the target node's derived binding.
	ws, release, err := r.readState(ctx)
	if err != nil {
		return "", nil, err
	}
	defer release()

	// Decode the addressed graph and require the named node.
	snapshot, err := ReadFlowgraph(ctx, ws, r.key)
	if err != nil {
		return "", nil, err
	}
	node := snapshot.GetState().GetNodes()[nodeID]
	if node == nil {
		return "", nil, errors.New("Flowgraph node not found")
	}

	// Derive only this node's ports, including an object binding when present.
	bindings, err := ReadBindings(ctx, ws, r.bus, r.engineID, &Flowgraph{Nodes: map[string]*FlowgraphNode{nodeID: node}})
	if err != nil {
		return "", nil, err
	}
	if found := findNodePort(snapshot.GetState(), bindings, nodeID, port); found == nil || !accepts(found) {
		return "", nil, errors.Errorf("Flowgraph %s port not found", kind)
	}

	// Select either the explicitly targeted Device copy or the default primary placement.
	placement, err := selectNodeDevicePlacement(snapshot.GetPlacements()[nodeID], targetDeviceKey)
	if err != nil {
		return "", nil, err
	}
	key := placement.GetObjectKey()
	if err := world_types.CheckObjectType(ctx, ws, key, s4wave_device.DeviceTypeID); err != nil {
		return "", nil, err
	}

	// Retain the Device only while reading its body.
	obj, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return "", nil, err
	}
	if !found {
		return "", nil, world.ErrObjectNotFound
	}
	device, err := s4wave_world.ReadWorldBlock[s4wave_device.Device](ctx, obj)
	if err != nil {
		return "", nil, err
	}
	return key, device, nil
}

// selectNodeDevicePlacement selects the canonical primary Device placement when
// targetDeviceKey is empty, or requires an exact matching Device copy when set.
func selectNodeDevicePlacement(placements *FlowgraphPlacements, targetDeviceKey string) (*FlowgraphPlacement, error) {
	// Preserve default primary copy selection when no target Device is specified.
	if targetDeviceKey == "" {
		placement := placements.First()
		if placement.GetKind() != FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE {
			return nil, errors.New("Flowgraph node is not placed on a Device")
		}
		return placement, nil
	}

	// Require an exact Device placement matching the requested copy.
	for _, copyPlacement := range placements.GetCopies() {
		if copyPlacement.GetKind() == FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE &&
			copyPlacement.GetObjectKey() == targetDeviceKey {
			return copyPlacement, nil
		}
	}
	return nil, errors.New("Flowgraph node is not placed on target Device")
}

// parseNodePortRoute splits "<node>/<port>" or "<node>/<port>/<device>" while
// validating raw inputs for control bytes before any whitespace check.
func parseNodePortRoute(route string) (string, string, string, error) {
	// Reject any raw ASCII control byte before splitting or checking whitespace.
	if hasControlByte(route) {
		return "", "", "", errors.New("port route contains control characters")
	}

	// Split node ID, port name, and optional target Device object key.
	nodeID, rest, ok := strings.Cut(route, "/")
	if !ok {
		return "", "", "", errors.New("port route must be <node>/<port> or <node>/<port>/<device>")
	}
	port, deviceKey, hasDevice := strings.Cut(rest, "/")
	if err := validateNodePortSegments(nodeID, port); err != nil {
		return "", "", "", err
	}
	if hasDevice {
		if err := validateTargetDeviceKey(deviceKey); err != nil {
			return "", "", "", err
		}
	}
	return nodeID, port, deviceKey, nil
}

// validateNodePortSegments rejects control bytes and invalid node or port IDs.
func validateNodePortSegments(nodeID, port string) error {
	if hasControlByte(nodeID) || hasControlByte(port) {
		return errors.New("node and port must not contain control characters")
	}
	if !validID(nodeID) || !validID(port) {
		return errors.New("node and port must be nonempty path segments")
	}
	return nil
}

// validateTargetDeviceKey validates a raw target Device object key before any
// trimming, rejecting ASCII control bytes, surrounding whitespace, and empty keys.
func validateTargetDeviceKey(deviceKey string) error {
	if hasControlByte(deviceKey) {
		return errors.New("target Device key must not contain control characters")
	}
	if deviceKey == "" || strings.TrimSpace(deviceKey) != deviceKey {
		return errors.New("target Device key must be nonempty and trimmed")
	}
	return nil
}

// hasControlByte reports whether s contains any ASCII control byte (0x00-0x1F or 0x7F).
func hasControlByte(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
