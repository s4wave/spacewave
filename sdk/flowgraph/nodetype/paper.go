package flowgraph_nodetype

import (
	"context"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/paper"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// paperEquipment serves every printer and scanner its Device can reach to the
// writers of the Space holding the Flowgraph, and connects the Device to the
// Printers and Scanners of the Space. The Device finds them itself, so the node
// has no parameters.
type paperEquipment struct{}

// GetDisplayName returns the name shown for the node type.
func (paperEquipment) GetDisplayName() string {
	return "Printers & Scanners"
}

// GetPorts returns no ports, since callers reach the equipment through the
// Device.
func (paperEquipment) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return nil
}

// GetConfigIDs returns the paper controller config ID.
func (paperEquipment) GetConfigIDs() []string {
	return []string{paper.ConfigID}
}

// Compile runs the paper controller on the Device's Session.
func (paperEquipment) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	conf := &paper.Config{
		SpaceId: node.SpaceID, ProtocolId: string(paper.ProtocolID(node.CapabilityID())),
		EngineId: node.EngineID, DeviceObjectKey: node.DeviceKey,
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	return map[string]config.Config{"paper": conf}, nil
}

// GetCapability publishes the protocol that carries the calls, which a Device
// keeps once.
func (paperEquipment) GetCapability(
	_ context.Context,
	_ world.WorldState,
	node *s4wave_flowgraph.PlacedFlowgraphNode,
) (*s4wave_device.DeviceCapability, error) {
	return &s4wave_device.DeviceCapability{
		Kind:  s4wave_device.DeviceCapabilityKindPaper,
		Label: "Printers & Scanners",
		Link:  &s4wave_device.DeviceCapabilityLink{ProtocolId: string(paper.ProtocolID(node.CapabilityID()))},
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: node.CapabilityID(),
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
	}, nil
}

// _ is a type assertion.
var (
	_ s4wave_flowgraph.FlowgraphNodeType       = paperEquipment{}
	_ s4wave_flowgraph.FlowgraphNodeCapability = paperEquipment{}
)
