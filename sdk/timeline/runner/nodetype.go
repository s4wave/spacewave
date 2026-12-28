package s4wave_timeline_runner

import (
	"context"
	"strconv"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeID selects the timeline-runner Flowgraph node type.
const NodeTypeID = "timeline-runner"

// Output port names declared by timeline-runner.
const (
	// RunPort serves TimelineRunService SRPC on a Flowgraph stream port.
	RunPort = "run"
	// ClockPort serves Bifrost RTT clock synchronization on track/clock.
	ClockPort = "clock"
	// AudioPort emits timed audio tracks on track/audio.
	AudioPort = "audio"
	// ControlPort emits continuous control curves on track/control.
	ControlPort = "control"
	// SignalPort emits discrete cues and signals on track/signal.
	SignalPort = "signal"
	// SpatialPort emits 3D pose tracks on track/pose.
	SpatialPort = "spatial"
)

// RunPortTypeID is the Flowgraph stream port type ID used by RunPort so
// clients open TimelineRunService through FlowgraphResource.OpenNodePort.
const RunPortTypeID = "stream"

// ParamSyncIntervalMs optionally overrides the RTT clock sync interval in ms.
const ParamSyncIntervalMs = "sync-interval-ms"

// ParamLeaseTTLMs optionally overrides the control lease TTL in ms.
const ParamLeaseTTLMs = "lease-ttl-ms"

// NodeType is the timeline-runner Flowgraph node type. A placed runner binds
// a spacewave/timeline object (with Reads=false) and therefore holds exclusive
// <flowgraph/controls> custody of that Timeline.
type NodeType struct{}

// GetDisplayName returns the human-readable node type name.
func (NodeType) GetDisplayName() string {
	return "Timeline Runner"
}

// GetPorts returns the run stream port and the clock, audio, control, signal,
// and spatial output track ports declared by a timeline-runner node.
func (NodeType) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return []*s4wave_flowgraph.FlowgraphPort{
		{
			Name:      RunPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    RunPortTypeID,
		},
		{
			Name:      ClockPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    s4wave_flowgraph.ClockTrackPortTypeID,
		},
		{
			Name:      AudioPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    s4wave_flowgraph.AudioTrackPortTypeID,
		},
		{
			Name:      ControlPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    s4wave_flowgraph.ControlTrackPortTypeID,
		},
		{
			Name:      SignalPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    s4wave_flowgraph.SignalTrackPortTypeID,
		},
		{
			Name:      SpatialPort,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    s4wave_flowgraph.PoseTrackPortTypeID,
		},
	}
}

// GetConfigIDs returns the timeline-runner controller config ID.
func (NodeType) GetConfigIDs() []string {
	return []string{ConfigID}
}

// Compile constructs the timeline-runner controller Config for a placed node.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	conf, err := NewConfigFromNode(node)
	if err != nil {
		return nil, err
	}
	return map[string]config.Config{"timeline-runner": conf}, nil
}

// NewConfigFromNode builds a validated timeline-runner Config from a placed
// Flowgraph node, refusing read-only bindings so the runner holds exclusive
// <flowgraph/controls> custody of its Timeline.
func NewConfigFromNode(node *s4wave_flowgraph.PlacedFlowgraphNode) (*Config, error) {
	// Require a controlling (non-read-only) binding to a Timeline object.
	if node.Node.GetReads() {
		return nil, errors.New("timeline-runner cannot bind its timeline read-only; it requires <flowgraph/controls>")
	}
	clockProto, err := s4wave_flowgraph.NodePortProtocolID(node.FlowgraphKey, node.NodeID, ClockPort)
	if err != nil {
		return nil, err
	}
	runProto, err := s4wave_flowgraph.NodePortProtocolID(node.FlowgraphKey, node.NodeID, RunPort)
	if err != nil {
		return nil, err
	}
	conf := &Config{
		EngineId:        node.EngineID,
		TimelineKey:     node.Node.GetObjectKey(),
		FlowgraphKey:    node.FlowgraphKey,
		NodeId:          node.NodeID,
		LocalPeerId:     node.DevicePeerID,
		ClockProtocolId: string(clockProto),
		RunProtocolId:   string(runProto),
	}

	// Parse optional sync-interval-ms and lease-ttl-ms parameters when provided.
	if raw := node.Node.GetParameters()[ParamSyncIntervalMs]; raw != "" {
		ms, parseErr := strconv.ParseUint(raw, 10, 64)
		if parseErr != nil {
			return nil, errors.Errorf("parameter %s %q is not an unsigned integer", ParamSyncIntervalMs, raw)
		}
		conf.SyncIntervalMs = ms
	}
	if raw := node.Node.GetParameters()[ParamLeaseTTLMs]; raw != "" {
		ms, parseErr := strconv.ParseUint(raw, 10, 64)
		if parseErr != nil {
			return nil, errors.Errorf("parameter %s %q is not an unsigned integer", ParamLeaseTTLMs, raw)
		}
		conf.LeaseTtlMs = ms
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	return conf, nil
}

// VerifyControl checks that the Flowgraph node holds <flowgraph/controls> over
// its bound Timeline in ws.
func VerifyControl(ctx context.Context, ws world.WorldState, graphKey, nodeID string, node *s4wave_flowgraph.FlowgraphNode) error {
	if node.GetObjectKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "timeline-runner")
	}
	if node.GetReads() {
		return errors.New("timeline-runner requires write control, not read-only binding")
	}
	return s4wave_flowgraph.CheckControl(ctx, ws, graphKey, nodeID, node)
}

// _ is a type assertion.
var _ s4wave_flowgraph.FlowgraphNodeType = NodeType{}
