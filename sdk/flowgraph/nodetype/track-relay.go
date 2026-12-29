package flowgraph_nodetype

import (
	"context"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	track_relay "github.com/s4wave/spacewave/media/track/relay"
	"github.com/s4wave/spacewave/net/protocol"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

const (
	// trackRelayInPort is the upstream picture track input.
	trackRelayInPort = "in"
	// trackRelayOutPort is the relayed picture track output.
	trackRelayOutPort = "out"
)

// trackRelay fans out one upstream picture track to many downstream viewers
// without decoding or re-encoding frames.
type trackRelay struct{}

// GetDisplayName returns the name shown for the node type.
func (trackRelay) GetDisplayName() string {
	return "Track Relay"
}

// GetPorts returns the picture track input and output a new track relay declares.
func (trackRelay) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return []*s4wave_flowgraph.FlowgraphPort{{
		Name:      trackRelayInPort,
		Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
		TypeId:    s4wave_flowgraph.PictureTrackPortTypeID,
	}, {
		Name:      trackRelayOutPort,
		Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
		TypeId:    s4wave_flowgraph.PictureTrackPortTypeID,
	}}
}

// GetConfigIDs returns the track relay controller config ID.
func (trackRelay) GetConfigIDs() []string {
	return []string{track_relay.ConfigID}
}

// Compile starts the track relay controller on the Device's Session.
func (trackRelay) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	// Address the relayed output track on the out port.
	id, err := trackRelayProtocolID(node)
	if err != nil {
		return nil, err
	}
	cfg := &track_relay.Config{
		LocalPeerId: node.DevicePeerID,
		ProtocolId:  string(id),
		SpaceId:     node.SpaceID,
		Window:      4,
	}

	// Wire the single upstream track connected to the in port, when present.
	inputs, err := s4wave_flowgraph.TrackInputs(node, trackRelayInPort)
	if err != nil {
		return nil, err
	}
	switch len(inputs) {
	case 0:
	case 1:
		cfg.UpstreamPeerId = inputs[0].RemotePeerID
		cfg.UpstreamProtocolId = string(inputs[0].ProtocolID)
	default:
		return nil, errors.Errorf("in port has %d connections, want at most one upstream track", len(inputs))
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return map[string]config.Config{"track-relay": cfg}, nil
}

// GetCapability publishes the relayed track as a camera capability so viewers
// can open it directly or discover it automatically from the source Flowgraph.
func (trackRelay) GetCapability(_ context.Context, _ world.WorldState, node *s4wave_flowgraph.PlacedFlowgraphNode) (*s4wave_device.DeviceCapability, error) {
	id, err := trackRelayProtocolID(node)
	if err != nil {
		return nil, err
	}
	return &s4wave_device.DeviceCapability{
		Kind:  s4wave_device.DeviceCapabilityKindCamera,
		Label: "Camera Relay",
		Link:  &s4wave_device.DeviceCapabilityLink{ProtocolId: string(id)},
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: node.CapabilityID(),
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
	}, nil
}

// trackRelayProtocolID addresses the relay's output track by its out port.
func trackRelayProtocolID(node *s4wave_flowgraph.PlacedFlowgraphNode) (protocol.ID, error) {
	return s4wave_flowgraph.NodePortProtocolID(node.FlowgraphKey, node.NodeID, trackRelayOutPort)
}

// _ is a type assertion.
var (
	_ s4wave_flowgraph.FlowgraphNodeType       = trackRelay{}
	_ s4wave_flowgraph.FlowgraphNodeCapability = trackRelay{}
)
