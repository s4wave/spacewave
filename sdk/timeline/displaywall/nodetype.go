package s4wave_timeline_displaywall

import (
	"context"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeID selects the display-wall Flowgraph node type.
const NodeTypeID = "display-wall"

// Ports declared by a display-wall Flowgraph node.
const (
	// ClockPort subscribes to an upstream timeline-runner track/clock stream.
	ClockPort = "clock"
	// PosesPort subscribes to live SpatialFrame poses on track/pose, moving the
	// wall and any cue that follows a tracked frame.
	PosesPort = "poses"
)

// Flowgraph node parameters for display-wall.
const (
	// ParamFrameKey selects the SpatialFrame World key the wall is placed on.
	ParamFrameKey = "frame-key"
	// ParamWidthM sets the active-area width in meters.
	ParamWidthM = "width-m"
	// ParamHeightM sets the active-area height in meters.
	ParamHeightM = "height-m"
	// ParamTileCols sets the panel column count.
	ParamTileCols = "tile-cols"
	// ParamTileRows sets the panel row count.
	ParamTileRows = "tile-rows"
	// ParamTileWidthPx sets the pixel width of one panel.
	ParamTileWidthPx = "tile-width-px"
	// ParamTileHeightPx sets the pixel height of one panel.
	ParamTileHeightPx = "tile-height-px"
	// ParamHandoffDepthM sets the wall-to-lighting handoff distance in meters.
	ParamHandoffDepthM = "handoff-depth-m"
	// ParamCues lists the rendered spatial track IDs, separated by commas.
	ParamCues = "cues"
	// ParamCueRadiusM sets the field radius of every cue in meters.
	ParamCueRadiusM = "cue-radius-m"
	// ParamFrameIntervalMs overrides the render period in ms.
	ParamFrameIntervalMs = "frame-interval-ms"
)

// NodeType is the display-wall Flowgraph node type. It subscribes to
// track/clock and track/pose and renders the Timeline's spatial cues on a
// zero-bezel pixel canvas placed on a SpatialFrame.
type NodeType struct{}

// GetDisplayName returns the human-readable node type name.
func (NodeType) GetDisplayName() string {
	return "Display Wall"
}

// GetPorts returns the track/clock and track/pose inputs of a display-wall
// node.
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

// GetConfigIDs returns the display-wall controller config ID.
func (NodeType) GetConfigIDs() []string {
	return []string{ConfigID}
}

// Compile constructs the display-wall controller Config for a placed node.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	conf, err := NewConfigFromNode(node)
	if err != nil {
		return nil, err
	}
	return map[string]config.Config{NodeTypeID: conf}, nil
}

// NewConfigFromNode builds a validated display-wall Config from a placed
// Flowgraph node, wiring its track/clock and track/pose inputs.
func NewConfigFromNode(node *s4wave_flowgraph.PlacedFlowgraphNode) (*Config, error) {
	// Build the base configuration from the placement.
	conf := &Config{
		EngineId:     node.EngineID,
		TimelineKey:  node.Node.GetObjectKey(),
		FlowgraphKey: node.FlowgraphKey,
		NodeId:       node.NodeID,
		LocalPeerId:  node.DevicePeerID,
		Geometry:     &WallGeometry{},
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

// parseNodeParams parses display-wall node parameters into conf.
func parseNodeParams(params map[string]string, conf *Config) error {
	// Parse the wall frame and physical size.
	conf.FrameKey = params[ParamFrameKey]
	geom := conf.Geometry
	if err := parseFloatParam(params, ParamWidthM, &geom.WidthM); err != nil {
		return err
	}
	if err := parseFloatParam(params, ParamHeightM, &geom.HeightM); err != nil {
		return err
	}
	if err := parseFloatParam(params, ParamHandoffDepthM, &geom.HandoffDepthM); err != nil {
		return err
	}

	// Parse the panel tiling.
	for key, dst := range map[string]*uint32{
		ParamTileCols:     &geom.TileCols,
		ParamTileRows:     &geom.TileRows,
		ParamTileWidthPx:  &geom.TileWidthPx,
		ParamTileHeightPx: &geom.TileHeightPx,
	} {
		if err := parseUint32Param(params, key, dst); err != nil {
			return err
		}
	}

	// Parse the cue list, sharing the cue radius across every cue.
	var radius float64
	if err := parseFloatParam(params, ParamCueRadiusM, &radius); err != nil {
		return err
	}
	for id := range strings.SplitSeq(params[ParamCues], ",") {
		if id = strings.TrimSpace(id); id != "" {
			conf.Cues = append(conf.Cues, &WallCue{TrackId: id, RadiusM: radius})
		}
	}

	// Parse the optional render period.
	return parseUint64Param(params, ParamFrameIntervalMs, &conf.FrameIntervalMs)
}

// parseFloatParam parses an optional float64 parameter into dst.
func parseFloatParam(params map[string]string, key string, dst *float64) error {
	// Skip unset keys and parse the value.
	raw := params[key]
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return errors.Errorf("invalid %s %q", key, raw)
	}
	*dst = v
	return nil
}

// parseUint32Param parses an optional positive uint32 parameter into dst.
func parseUint32Param(params map[string]string, key string, dst *uint32) error {
	// Parse through the uint64 parser and narrow the result.
	var v uint64
	if err := parseUint64Param(params, key, &v); err != nil {
		return err
	}
	if v > 1<<32-1 {
		return errors.Errorf("invalid %s %d", key, v)
	}
	if v != 0 {
		*dst = uint32(v)
	}
	return nil
}

// parseUint64Param parses an optional positive uint64 parameter into dst.
func parseUint64Param(params map[string]string, key string, dst *uint64) error {
	// Skip unset keys; parse and require a strictly positive integer when set.
	raw := params[key]
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v == 0 {
		return errors.Errorf("invalid %s %q", key, raw)
	}
	*dst = v
	return nil
}

// _ is a type assertion.
var _ s4wave_flowgraph.FlowgraphNodeType = NodeType{}
