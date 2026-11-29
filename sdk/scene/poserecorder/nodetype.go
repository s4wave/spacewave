package s4wave_poserecorder

import (
	"context"
	"strconv"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeID selects the pose recorder node type.
const NodeTypeID = "pose-recorder"

// PosesPort is the recorder's pose track input.
const PosesPort = "poses"

// Recorder node parameters set the tolerance of each series.
const (
	// ParamPositionTolerance is the position tolerance in meters.
	ParamPositionTolerance = "position-tolerance"
	// ParamAngleTolerance is the orientation tolerance in degrees.
	ParamAngleTolerance = "angle-tolerance"
)

// NodeType is the pose recorder node type. Its node binds the timeseries
// object it writes and runs on the Device it is placed on.
type NodeType struct{}

// GetDisplayName returns the name shown for the node type.
func (NodeType) GetDisplayName() string {
	return "Pose Recorder"
}

// GetPorts returns the pose input a new node declares.
func (NodeType) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return []*s4wave_flowgraph.FlowgraphPort{{
		Name:      PosesPort,
		Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
		TypeId:    s4wave_flowgraph.PoseTrackPortTypeID,
	}}
}

// GetConfigIDs returns the recorder controller config ID.
func (NodeType) GetConfigIDs() []string {
	return []string{ConfigID}
}

// Compile returns the recorder controller config of the node.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	conf, err := NewConfigFromNode(node)
	if err != nil {
		return nil, err
	}
	return map[string]config.Config{"recorder": conf}, nil
}

// NewConfigFromNode builds the recorder config of a placed node, which must
// bind the timeseries object it writes. A node with no pose track connected
// records nothing.
func NewConfigFromNode(node *s4wave_flowgraph.PlacedFlowgraphNode) (*Config, error) {
	// Write the bound object from the node's Device.
	conf := &Config{
		EngineId:    node.EngineID,
		ObjectKey:   node.Node.GetObjectKey(),
		LocalPeerId: node.DevicePeerID,
	}

	// Subscribe to the one pose track connected to the poses port.
	inputs, err := s4wave_flowgraph.TrackInputs(node, PosesPort)
	if err != nil {
		return nil, err
	}
	switch len(inputs) {
	case 0:
	case 1:
		conf.Input = &PoseInput{RemotePeerId: inputs[0].RemotePeerID, ProtocolId: string(inputs[0].ProtocolID)}
	default:
		return nil, errors.Errorf("poses port has %d connections, want at most one pose track", len(inputs))
	}

	// Read the tolerances that the node sets.
	params := node.Node.GetParameters()
	for name, dst := range map[string]*float64{ParamPositionTolerance: &conf.PositionTolerance, ParamAngleTolerance: &conf.AngleTolerance} {
		if params[name] == "" {
			continue
		}
		v, err := strconv.ParseFloat(params[name], 64)
		if err != nil {
			return nil, errors.Errorf("parameter %s %q is not a number", name, params[name])
		}
		*dst = v
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	return conf, nil
}

// _ is a type assertion.
var _ s4wave_flowgraph.FlowgraphNodeType = NodeType{}
