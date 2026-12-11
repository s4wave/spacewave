package s4wave_timeline_lighting

import (
	"context"
	"strconv"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeID selects the spatial-lighting Flowgraph node type.
const NodeTypeID = "spatial-lighting"

// Ports declared by a spatial-lighting Flowgraph node.
const (
	// ClockPort subscribes to an upstream timeline-runner track/clock stream.
	ClockPort = "clock"
	// PosesPort subscribes to live SpatialFrame poses on track/pose, moving
	// fixtures and any cue that follows a tracked frame.
	PosesPort = "poses"
)

// Flowgraph node parameters for spatial-lighting.
const (
	// ParamPatch is the fixture Patch as protobuf JSON.
	ParamPatch = "patch"
	// ParamDestination is the sACN UDP destination host:port; empty uses
	// E1.31 multicast.
	ParamDestination = "destination"
	// ParamSourceName is the E1.31 source name.
	ParamSourceName = "source-name"
	// ParamPriority is the E1.31 priority from 1 to 200.
	ParamPriority = "priority"
	// ParamRefreshIntervalMs overrides the keep-alive refresh period in ms.
	ParamRefreshIntervalMs = "refresh-interval-ms"
)

// NodeType is the spatial-lighting Flowgraph node type. It subscribes to
// track/clock and track/pose, aims fixtures placed on SpatialFrames at the
// Timeline's spatial tracks, and emits their DMX512 universes as sACN.
type NodeType struct{}

// GetDisplayName returns the human-readable node type name.
func (NodeType) GetDisplayName() string {
	return "Spatial Lighting"
}

// GetPorts returns the track/clock and track/pose inputs of a
// spatial-lighting node.
func (NodeType) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return []*s4wave_flowgraph.FlowgraphPort{
		{
			Name:      ClockPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    s4wave_flowgraph.ClockTrackPortTypeID,
		},
		{
			Name:      PosesPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    s4wave_flowgraph.PoseTrackPortTypeID,
		},
	}
}

// GetConfigIDs returns the spatial-lighting controller config ID.
func (NodeType) GetConfigIDs() []string {
	return []string{ConfigID}
}

// Compile constructs the spatial-lighting controller Config for a placed
// node.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	conf, err := NewConfigFromNode(node)
	if err != nil {
		return nil, err
	}
	return map[string]config.Config{NodeTypeID: conf}, nil
}

// NewConfigFromNode builds a validated spatial-lighting Config from a placed
// Flowgraph node, wiring its track/clock and track/pose inputs.
func NewConfigFromNode(node *s4wave_flowgraph.PlacedFlowgraphNode) (*Config, error) {
	// Build the base configuration from the placement.
	conf := &Config{
		EngineId:     node.EngineID,
		TimelineKey:  node.Node.GetObjectKey(),
		FlowgraphKey: node.FlowgraphKey,
		NodeId:       node.NodeID,
		LocalPeerId:  node.DevicePeerID,
	}

	// Bind at most one upstream connection on each input track port.
	var err error
	if conf.ClockInput, err = singleTrackInput(node, ClockPort, "track/clock"); err != nil {
		return nil, err
	}
	if conf.PoseInput, err = singleTrackInput(node, PosesPort, "track/pose"); err != nil {
		return nil, err
	}

	// Parse the node parameters and validate the resulting Config.
	if err := parseNodeParams(node.Node.GetParameters(), conf); err != nil {
		return nil, err
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	return conf, nil
}

// singleTrackInput resolves at most one upstream track input on portName.
func singleTrackInput(node *s4wave_flowgraph.PlacedFlowgraphNode, portName string, trackType string) (*TrackInput, error) {
	// Inspect connections targeting portName and reject multiple fan-in sources.
	inputs, err := s4wave_flowgraph.TrackInputs(node, portName)
	if err != nil {
		return nil, err
	}
	switch len(inputs) {
	case 0:
		return nil, nil
	case 1:
		return &TrackInput{
			RemotePeerId: inputs[0].RemotePeerID,
			ProtocolId:   string(inputs[0].ProtocolID),
		}, nil
	default:
		return nil, errors.Errorf("%s port has %d connections, want at most one %s", portName, len(inputs), trackType)
	}
}

// parseNodeParams parses spatial-lighting node parameters into conf.
func parseNodeParams(params map[string]string, conf *Config) error {
	// Decode the fixture patch.
	if raw := params[ParamPatch]; raw != "" {
		conf.Patch = &Patch{}
		if err := conf.Patch.UnmarshalJSON([]byte(raw)); err != nil {
			return errors.Wrap(err, "parse patch")
		}
	}

	// Copy the sACN output settings.
	conf.Destination = params[ParamDestination]
	conf.SourceName = params[ParamSourceName]
	if raw := params[ParamPriority]; raw != "" {
		v, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || v == 0 {
			return errors.Errorf("invalid %s %q", ParamPriority, raw)
		}
		conf.Priority = uint32(v)
	}

	// Parse the optional refresh period.
	if raw := params[ParamRefreshIntervalMs]; raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || v == 0 {
			return errors.Errorf("invalid %s %q", ParamRefreshIntervalMs, raw)
		}
		conf.RefreshIntervalMs = v
	}
	return nil
}

// _ is a type assertion.
var _ s4wave_flowgraph.FlowgraphNodeType = NodeType{}
