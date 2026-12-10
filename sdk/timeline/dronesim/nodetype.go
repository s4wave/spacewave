package s4wave_timeline_dronesim

import (
	"context"
	"strconv"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeID selects the drone-sim Flowgraph node type.
const NodeTypeID = "drone-sim"

// Ports declared by a drone-sim Flowgraph node.
const (
	// ClockPort subscribes to an upstream timeline-runner track/clock stream.
	ClockPort = "clock"
	// PosesPort publishes live 3D poses for all simulated drones on track/pose.
	PosesPort = "poses"
)

// Optional Flowgraph node parameters for drone-sim.
const (
	// ParamDroneCount overrides the simulated swarm size (default 20).
	ParamDroneCount = "drone-count"
	// ParamTickIntervalMs overrides the simulation step period in ms.
	ParamTickIntervalMs = "tick-interval-ms"
	// ParamWatchdogTimeoutMs overrides the interlock watchdog timeout in ms.
	ParamWatchdogTimeoutMs = "watchdog-timeout-ms"
)

// NodeType is the drone-sim Flowgraph node type. It subscribes to track/clock,
// simulates 20 drones each composed with a device-local SafetyInterlock, and
// publishes live poses on track/pose.
type NodeType struct{}

// GetDisplayName returns the human-readable node type name.
func (NodeType) GetDisplayName() string {
	return "Drone Swarm Simulator"
}

// GetPorts returns the track/clock input and track/pose output ports declared
// by a drone-sim node.
func (NodeType) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return []*s4wave_flowgraph.FlowgraphPort{
		{
			Name:      ClockPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    s4wave_flowgraph.ClockTrackPortTypeID,
		},
		{
			Name:      PosesPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    s4wave_flowgraph.PoseTrackPortTypeID,
		},
	}
}

// GetConfigIDs returns the drone-sim controller config ID.
func (NodeType) GetConfigIDs() []string {
	return []string{ConfigID}
}

// Compile constructs the drone-sim controller Config for a placed node.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	conf, err := NewConfigFromNode(node)
	if err != nil {
		return nil, err
	}
	return map[string]config.Config{"drone-sim": conf}, nil
}

// NewConfigFromNode builds a validated drone-sim Config from a placed
// Flowgraph node, wiring its track/clock input and track/pose output protocol.
func NewConfigFromNode(node *s4wave_flowgraph.PlacedFlowgraphNode) (*Config, error) {
	// Derive the poses output protocol ID and base configuration.
	posesProto, err := s4wave_flowgraph.NodePortProtocolID(node.FlowgraphKey, node.NodeID, PosesPort)
	if err != nil {
		return nil, err
	}
	conf := &Config{
		EngineId:        node.EngineID,
		TimelineKey:     node.Node.GetObjectKey(),
		FlowgraphKey:    node.FlowgraphKey,
		NodeId:          node.NodeID,
		LocalPeerId:     node.DevicePeerID,
		PosesProtocolId: string(posesProto),
	}

	// Bind at most one upstream track/clock connection on the clock input port.
	inputs, err := s4wave_flowgraph.TrackInputs(node, ClockPort)
	if err != nil {
		return nil, err
	}
	switch len(inputs) {
	case 0:
	case 1:
		conf.ClockInput = &ClockInput{
			RemotePeerId: inputs[0].RemotePeerID,
			ProtocolId:   string(inputs[0].ProtocolID),
		}
	default:
		return nil, errors.Errorf("clock port has %d connections, want at most one track/clock", len(inputs))
	}

	// Parse optional numeric parameters and validate the resulting Config.
	if err := parseNodeParams(node.Node.GetParameters(), conf); err != nil {
		return nil, err
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	return conf, nil
}

// parseNodeParams parses optional drone-sim uint parameters into conf.
func parseNodeParams(params map[string]string, conf *Config) error {
	// Parse drone-count if provided.
	if raw := params[ParamDroneCount]; raw != "" {
		v, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || v == 0 {
			return errors.Errorf("parameter %s %q must be a positive uint32", ParamDroneCount, raw)
		}
		conf.DroneCount = uint32(v)
	}

	// Parse tick-interval-ms and watchdog-timeout-ms if provided.
	if raw := params[ParamTickIntervalMs]; raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return errors.Errorf("parameter %s %q is not an unsigned integer", ParamTickIntervalMs, raw)
		}
		conf.TickIntervalMs = v
	}
	if raw := params[ParamWatchdogTimeoutMs]; raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return errors.Errorf("parameter %s %q is not an unsigned integer", ParamWatchdogTimeoutMs, raw)
		}
		conf.WatchdogTimeoutMs = v
	}
	return nil
}

// _ is a type assertion.
var _ s4wave_flowgraph.FlowgraphNodeType = NodeType{}
