package s4wave_tagdetector

import (
	"context"
	"strconv"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/protocol"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeID selects the AprilTag detector node type.
const NodeTypeID = "apriltag-detector"

const (
	// FramesPort is the detector's picture track input.
	FramesPort = "frames"
	// PosesPort is the detector's pose track output. A SpatialFrame whose
	// LivePose names the node and this port follows it.
	PosesPort = "poses"
)

// Detector node parameters describe the camera that takes the pictures, in
// pixels, and how much to shrink each picture.
const (
	// ParamFx is the horizontal focal length.
	ParamFx = "fx"
	// ParamFy is the vertical focal length.
	ParamFy = "fy"
	// ParamCx is the horizontal principal point.
	ParamCx = "cx"
	// ParamCy is the vertical principal point.
	ParamCy = "cy"
	// ParamDecimate shrinks the picture by this factor before finding edges.
	ParamDecimate = "decimate"
)

// NodeType is the AprilTag detector node type. Its node runs a detector on
// the Device it is placed on.
type NodeType struct{}

// GetDisplayName returns the name shown for the node type.
func (NodeType) GetDisplayName() string {
	return "AprilTag Detector"
}

// GetPorts returns the picture input and the pose output a new node declares.
func (NodeType) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return []*s4wave_flowgraph.FlowgraphPort{{
		Name:      FramesPort,
		Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
		TypeId:    s4wave_flowgraph.PictureTrackPortTypeID,
	}, {
		Name:      PosesPort,
		Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
		TypeId:    s4wave_flowgraph.PoseTrackPortTypeID,
	}}
}

// GetConfigIDs returns the detector controller config ID.
func (NodeType) GetConfigIDs() []string {
	return []string{ConfigID}
}

// Compile returns the detector controller config of the node.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	conf, err := NewConfigFromNode(node)
	if err != nil {
		return nil, err
	}
	return map[string]config.Config{"detector": conf}, nil
}

// NewConfigFromNode builds the detector config of a placed node. A node with
// no camera connected still serves its pose track, with no poses.
func NewConfigFromNode(node *s4wave_flowgraph.PlacedFlowgraphNode) (*Config, error) {
	// Address the pose track on the poses port.
	id, err := posesProtocolID(node)
	if err != nil {
		return nil, err
	}
	conf := &Config{
		EngineId:     node.EngineID,
		FlowgraphKey: node.FlowgraphKey,
		NodeId:       node.NodeID,
		ProtocolId:   string(id),
		LocalPeerId:  node.DevicePeerID,
		SpaceId:      node.SpaceID,
	}

	// Subscribe to the one camera connected to the frames port.
	inputs, err := s4wave_flowgraph.TrackInputs(node, FramesPort)
	if err != nil {
		return nil, err
	}
	switch len(inputs) {
	case 0:
	case 1:
		conf.Input = &PictureInput{RemotePeerId: inputs[0].RemotePeerID, ProtocolId: string(inputs[0].ProtocolID)}
	default:
		return nil, errors.Errorf("frames port has %d connections, want at most one camera", len(inputs))
	}

	// Read the camera model and the decimation.
	params := node.Node.GetParameters()
	cam := &Camera{}
	for name, dst := range map[string]*float64{ParamFx: &cam.Fx, ParamFy: &cam.Fy, ParamCx: &cam.Cx, ParamCy: &cam.Cy} {
		v, err := strconv.ParseFloat(params[name], 64)
		if err != nil {
			return nil, errors.Errorf("parameter %s %q is not a number", name, params[name])
		}
		*dst = v
	}
	conf.Camera = cam
	if d := params[ParamDecimate]; d != "" {
		v, err := strconv.ParseFloat(d, 32)
		if err != nil {
			return nil, errors.Errorf("parameter %s %q is not a number", ParamDecimate, d)
		}
		conf.Decimate = float32(v)
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	return conf, nil
}

// GetCapability publishes the protocol viewers use to subscribe to the poses.
func (NodeType) GetCapability(_ context.Context, _ world.WorldState, node *s4wave_flowgraph.PlacedFlowgraphNode) (*s4wave_device.DeviceCapability, error) {
	id, err := posesProtocolID(node)
	if err != nil {
		return nil, err
	}
	return &s4wave_device.DeviceCapability{
		Kind:  s4wave_device.DeviceCapabilityKindPoseTrack,
		Label: "AprilTag Poses",
		Link:  &s4wave_device.DeviceCapabilityLink{ProtocolId: string(id)},
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: node.CapabilityID(),
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
	}, nil
}

// posesProtocolID addresses the pose track by its poses port.
func posesProtocolID(node *s4wave_flowgraph.PlacedFlowgraphNode) (protocol.ID, error) {
	return s4wave_flowgraph.NodePortProtocolID(node.FlowgraphKey, node.NodeID, PosesPort)
}

// _ is a type assertion.
var (
	_ s4wave_flowgraph.FlowgraphNodeType       = NodeType{}
	_ s4wave_flowgraph.FlowgraphNodeCapability = NodeType{}
)
