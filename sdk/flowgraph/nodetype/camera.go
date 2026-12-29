package flowgraph_nodetype

import (
	"context"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/s4wave/spacewave/db/world"
	camera_service "github.com/s4wave/spacewave/media/camera"
	"github.com/s4wave/spacewave/net/protocol"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

const (
	// cameraDeviceParameter identifies the local capture device on a camera node.
	cameraDeviceParameter = "device"
	// cameraPatternParameter selects the test pattern of a camera with no
	// device: "tags" for the AprilTag pattern, otherwise the color bars.
	cameraPatternParameter = "pattern"
	// cameraEncryptParameter set to "true" encrypts each frame once with the
	// Space's key epochs, so track relays forward only ciphertext. Track
	// consumers that do not decrypt, such as the tag detector, need it unset.
	cameraEncryptParameter = "encrypt"
	// cameraFramesPort is the camera's picture track output.
	cameraFramesPort = "frames"
)

// camera serves a camera track on the Device that runs the node.
type camera struct{}

// GetDisplayName returns the name shown for the node type.
func (camera) GetDisplayName() string {
	return "Camera"
}

// GetPorts returns the picture track output a new camera declares.
func (camera) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return []*s4wave_flowgraph.FlowgraphPort{{
		Name:      cameraFramesPort,
		Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
		TypeId:    s4wave_flowgraph.PictureTrackPortTypeID,
	}}
}

// GetConfigIDs returns the camera controller config ID.
func (camera) GetConfigIDs() []string {
	return []string{camera_service.ConfigID}
}

// Compile starts the camera controller on the Device's Session. Viewers and
// connected nodes share its one track on the frames port's protocol.
func (camera) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	// Serve the track on the frames port, from the device or the pattern.
	id, err := cameraProtocolID(node)
	if err != nil {
		return nil, err
	}
	params := node.Node.GetParameters()
	pattern := camera_service.TestPattern_TEST_PATTERN_BARS
	if params[cameraPatternParameter] == "tags" {
		pattern = camera_service.TestPattern_TEST_PATTERN_TAGS
	}
	cfg := &camera_service.Config{
		Device:     params[cameraDeviceParameter],
		ProtocolId: string(id),
		Pattern:    pattern,
		SpaceId:    node.SpaceID,
	}

	// Encrypt frames with the key epochs of the Space holding the node.
	if params[cameraEncryptParameter] == "true" {
		cfg.FrameKeyEngineId = node.EngineID
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
	}
	return map[string]config.Config{"camera": cfg}, nil
}

// GetCapability publishes the protocol viewers use to subscribe to the camera.
func (camera) GetCapability(_ context.Context, _ world.WorldState, node *s4wave_flowgraph.PlacedFlowgraphNode) (*s4wave_device.DeviceCapability, error) {
	id, err := cameraProtocolID(node)
	if err != nil {
		return nil, err
	}
	return &s4wave_device.DeviceCapability{
		Kind:  s4wave_device.DeviceCapabilityKindCamera,
		Label: "Camera",
		Link:  &s4wave_device.DeviceCapabilityLink{ProtocolId: string(id)},
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: node.CapabilityID(),
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
	}, nil
}

// cameraProtocolID addresses the camera's track by its frames port.
func cameraProtocolID(node *s4wave_flowgraph.PlacedFlowgraphNode) (protocol.ID, error) {
	return s4wave_flowgraph.NodePortProtocolID(node.FlowgraphKey, node.NodeID, cameraFramesPort)
}

// _ is a type assertion.
var (
	_ s4wave_flowgraph.FlowgraphNodeType       = camera{}
	_ s4wave_flowgraph.FlowgraphNodeCapability = camera{}
)
