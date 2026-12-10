package s4wave_timeline_dronefollower

import (
	"context"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeID selects the drone-follower Flowgraph node type.
const NodeTypeID = "drone-follower"

// Ports declared by a drone-follower Flowgraph node.
const (
	// ClockPort subscribes to an upstream timeline-runner track/clock stream.
	ClockPort = "clock"
	// LocalizationPort subscribes to a 6DoF pose source (apriltag-detector or
	// optical mocap) on track/pose.
	LocalizationPort = "localization"
	// SignalPort subscribes to a physical/hardware E-Stop trigger on track/signal.
	SignalPort = "signal"
	// TelemetryPort publishes live drone telemetry poses on track/pose.
	TelemetryPort = "telemetry"
)

// Optional Flowgraph node parameters for drone-follower.
const (
	// ParamTrackID selects the spatial track ID on the bound Timeline.
	ParamTrackID = "track-id"
	// ParamFrameKey selects the SpatialFrame World key for the followed drone.
	ParamFrameKey = "frame-key"
	// ParamDriver selects the flight controller driver ("sitl", "mavlink", "px4").
	ParamDriver = "driver"
	// ParamTickIntervalMs overrides the flight control loop step period in ms.
	ParamTickIntervalMs = "tick-interval-ms"
	// ParamWatchdogTimeoutMs overrides the interlock watchdog timeout in ms.
	ParamWatchdogTimeoutMs = "watchdog-timeout-ms"
	// ParamPoseTimeoutMs overrides the localization dropout timeout in ms.
	ParamPoseTimeoutMs = "pose-timeout-ms"
)

// NodeType is the drone-follower Flowgraph node type. It subscribes to
// track/clock, track/pose localization, and track/signal E-Stop, composes a
// device-local SafetyInterlock, drives a FlightController backend (MAVLink/PX4,
// SITL, or future adapters), and publishes live telemetry poses on track/pose.
type NodeType struct{}

// GetDisplayName returns the human-readable node type name.
func (NodeType) GetDisplayName() string {
	return "Drone Follower"
}

// GetPorts returns the track/clock, track/pose, and track/signal inputs and
// the track/pose telemetry output declared by a drone-follower node.
func (NodeType) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return []*s4wave_flowgraph.FlowgraphPort{
		{
			Name:      ClockPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    s4wave_flowgraph.ClockTrackPortTypeID,
		},
		{
			Name:      LocalizationPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    s4wave_flowgraph.PoseTrackPortTypeID,
		},
		{
			Name:      SignalPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    s4wave_flowgraph.SignalTrackPortTypeID,
		},
		{
			Name:      TelemetryPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    s4wave_flowgraph.PoseTrackPortTypeID,
		},
	}
}

// GetConfigIDs returns the drone-follower controller config ID.
func (NodeType) GetConfigIDs() []string {
	return []string{ConfigID}
}

// Compile constructs the drone-follower controller Config for a placed node.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	conf, err := NewConfigFromNode(node)
	if err != nil {
		return nil, err
	}
	return map[string]config.Config{"drone-follower": conf}, nil
}

// NewConfigFromNode builds a validated drone-follower Config from a placed
// Flowgraph node, wiring its track/clock, track/pose, and track/signal inputs
// and its track/pose telemetry output protocol.
func NewConfigFromNode(node *s4wave_flowgraph.PlacedFlowgraphNode) (*Config, error) {
	// Derive the telemetry output protocol ID and base configuration.
	telProto, err := s4wave_flowgraph.NodePortProtocolID(node.FlowgraphKey, node.NodeID, TelemetryPort)
	if err != nil {
		return nil, err
	}
	conf := &Config{
		EngineId:            node.EngineID,
		TimelineKey:         node.Node.GetObjectKey(),
		FlowgraphKey:        node.FlowgraphKey,
		NodeId:              node.NodeID,
		LocalPeerId:         node.DevicePeerID,
		TelemetryProtocolId: string(telProto),
	}

	// Bind at most one upstream connection on each input track port.
	if conf.ClockInput, err = singleTrackInput(node, ClockPort, "track/clock"); err != nil {
		return nil, err
	}
	if conf.LocalizationInput, err = singleTrackInput(node, LocalizationPort, "track/pose"); err != nil {
		return nil, err
	}
	if conf.SignalInput, err = singleTrackInput(node, SignalPort, "track/signal"); err != nil {
		return nil, err
	}

	// Parse optional node parameters and validate the resulting Config.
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

// parseNodeParams parses optional drone-follower node parameters into conf.
func parseNodeParams(params map[string]string, conf *Config) error {
	// Copy string identifiers and parse optional driver selection.
	if v := params[ParamTrackID]; v != "" {
		conf.TrackId = v
	}
	if v := params[ParamFrameKey]; v != "" {
		conf.FrameKey = v
	}
	if v := params[ParamDriver]; v != "" {
		driver, err := parseDriverKind(v)
		if err != nil {
			return err
		}
		conf.Driver = driver
	}

	// Parse optional timing parameters in milliseconds.
	if err := parsePositiveUintParam(params, ParamTickIntervalMs, &conf.TickIntervalMs); err != nil {
		return err
	}
	if err := parsePositiveUintParam(params, ParamWatchdogTimeoutMs, &conf.WatchdogTimeoutMs); err != nil {
		return err
	}
	return parsePositiveUintParam(params, ParamPoseTimeoutMs, &conf.PoseTimeoutMs)
}

// parseDriverKind converts a string driver name into a DriverKind enum.
func parseDriverKind(raw string) (DriverKind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "sitl":
		return DriverKind_DRIVER_KIND_SITL, nil
	case "mavlink", "px4":
		return DriverKind_DRIVER_KIND_MAVLINK, nil
	default:
		return DriverKind_DRIVER_KIND_UNSPECIFIED, errors.Errorf("unknown driver %q", raw)
	}
}

// parsePositiveUintParam parses an optional positive uint64 parameter into dst.
func parsePositiveUintParam(params map[string]string, key string, dst *uint64) error {
	// Skip unset keys; parse and require a strictly positive integer when set.
	raw, ok := params[key]
	if !ok || raw == "" {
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
