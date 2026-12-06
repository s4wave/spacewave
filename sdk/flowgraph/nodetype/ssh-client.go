package flowgraph_nodetype

import (
	"context"

	"github.com/aperturerobotics/controllerbus/config"
	terminal_sshdelegate "github.com/s4wave/spacewave/core/terminal/sshdelegate"
	"github.com/s4wave/spacewave/db/world"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
)

// sshClientEntry identifies the one entry an SSH Client node compiles to.
const sshClientEntry = "ssh-client"

// sshClient serves delegated SSH connections from its Device to the peers of
// the Device's account. A Device whose Flowgraph does not place the node or
// whose DevicePolicy disallows ssh-client serves no delegated SSH.
type sshClient struct{}

// GetDisplayName returns the name shown for the node type.
func (sshClient) GetDisplayName() string {
	return "SSH Client"
}

// GetPorts returns no ports, since delegated SSH is reached through the Device.
func (sshClient) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return nil
}

// GetConfigIDs returns the delegated SSH client controller config ID.
func (sshClient) GetConfigIDs() []string {
	return []string{terminal_sshdelegate.ConfigID}
}

// Compile runs the delegated SSH client controller on the Device's Session.
func (sshClient) Compile(context.Context, *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	return map[string]config.Config{sshClientEntry: &terminal_sshdelegate.Config{}}, nil
}

// GetCapability returns the delegated SSH client capability summary.
func (sshClient) GetCapability(
	_ context.Context,
	_ world.WorldState,
	node *s4wave_flowgraph.PlacedFlowgraphNode,
) (*s4wave_device.DeviceCapability, error) {
	return &s4wave_device.DeviceCapability{
		Kind:  s4wave_device.DeviceCapabilityKindSshClient,
		Label: "SSH Client",
		Link: &s4wave_device.DeviceCapabilityLink{
			ProtocolId: string(s4wave_terminal.SshTerminalProtocolID),
		},
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: node.CapabilityID(),
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
	}, nil
}

// _ is a type assertion
var _ s4wave_flowgraph.FlowgraphNodeType = sshClient{}

// _ is a type assertion
var _ s4wave_flowgraph.FlowgraphNodeCapability = sshClient{}
