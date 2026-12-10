package s4wave_flowgraph

import (
	"github.com/s4wave/spacewave/net/protocol"
)

// PictureTrackPortTypeID is the data contract of a port that carries a picture
// track, the frame track's codec. A connection joins two track ports only when
// both name the same codec.
const PictureTrackPortTypeID = "track/picture"

// PoseTrackPortTypeID is the data contract of a port that carries a pose
// track, the live poses of a set of SpatialFrames.
const PoseTrackPortTypeID = "track/pose"

// ClockTrackPortTypeID is the data contract of a port that carries a timeline
// clock track and Bifrost RTT clock synchronization.
const ClockTrackPortTypeID = "track/clock"

// AudioTrackPortTypeID is the data contract of a port that carries a timed
// audio track.
const AudioTrackPortTypeID = "track/audio"

// ControlTrackPortTypeID is the data contract of a port that carries a
// continuous control curve or actuator parameter track.
const ControlTrackPortTypeID = "track/control"

// SignalTrackPortTypeID is the data contract of a port that carries discrete
// cue and trigger signal events.
const SignalTrackPortTypeID = "track/signal"

// TrackPortTypeIDs lists all built-in Flowgraph track port type IDs.
var TrackPortTypeIDs = []string{
	PictureTrackPortTypeID,
	PoseTrackPortTypeID,
	ClockTrackPortTypeID,
	AudioTrackPortTypeID,
	ControlTrackPortTypeID,
	SignalTrackPortTypeID,
}

// TrackInput is one connection that arrives at a node's track input port.
type TrackInput struct {
	// ConnectionID is the graph-local ID of the connection.
	ConnectionID string
	// RemotePeerID is the peer ID of the Device running the output node.
	RemotePeerID string
	// ProtocolID is the control protocol of the output port's track.
	ProtocolID protocol.ID
}

// TrackInputs returns the connections that arrive at the input port of the
// placed node, each with the track it subscribes to on the output node's
// Device. The output node serves its track on the port's NodePortProtocolID.
// A connection whose output node is on no Device is left out until it is
// placed, since no Device serves its track.
func TrackInputs(node *PlacedFlowgraphNode, port string) ([]TrackInput, error) {
	var inputs []TrackInput
	for _, conn := range node.Connections {
		// Select the connections that end at this node's port.
		c := conn.Connection
		if c.GetInputNode() != node.NodeID || c.GetInputPort() != port || conn.RemoteDevicePeerID == "" {
			continue
		}

		// Address the output port's track on its Device.
		id, err := NodePortProtocolID(node.FlowgraphKey, c.GetOutputNode(), c.GetOutputPort())
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, TrackInput{ConnectionID: conn.ID, RemotePeerID: conn.RemoteDevicePeerID, ProtocolID: id})
	}
	return inputs, nil
}
