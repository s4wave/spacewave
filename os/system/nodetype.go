// Package os_system is the os/system Flowgraph node: placed on a Device
// running Spacewave OS and bound to an os/release object, it moves the Device
// to the release's image. The node serves the release to the Device's
// console, which stages it beside the running revision and boots it on
// trial. A trial that fails boots back to the accepted revision.
package os_system

import (
	"context"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// NodeTypeID selects the os/system node type. The node reads the os/release
// object its Device runs as its object: many Devices may follow one release,
// so the binding holds nothing.
const NodeTypeID = "os/system"

// RebootPolicyParameter selects when a placed os/system node reboots into a
// staged release. Supported values are auto_latest (default), manual,
// maintenance_window, and pinned.
const RebootPolicyParameter = "reboot_policy"

// NodeType is the os/system node type. Its node runs a system controller on
// the Device the node is placed on.
type NodeType struct{}

// GetDisplayName returns the name shown for the node type.
func (NodeType) GetDisplayName() string {
	return "System"
}

// GetPorts returns no ports, since the node binds its release as its object.
func (NodeType) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return nil
}

// GetConfigIDs returns the system controller config ID.
func (NodeType) GetConfigIDs() []string {
	return []string{ConfigID}
}

// Compile returns the system controller config of the node.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	// A held release would let only one Device follow it.
	if !node.Node.GetReads() {
		return nil, errors.New("an os/system node reads its release; set reads on the node")
	}

	// Parse the optional reboot policy parameter so Flowgraph nodes honor
	// manual approval, maintenance windows, and pinning instead of silently
	// falling back to automatic reboots.
	policy, err := parseRebootPolicy(node.Node.GetParameters()[RebootPolicyParameter])
	if err != nil {
		return nil, err
	}

	// Build and validate the system controller config.
	conf := &Config{
		EngineId:     node.EngineID,
		ObjectKey:    node.Node.GetObjectKey(),
		RebootPolicy: policy,
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	return map[string]config.Config{"system": conf}, nil
}

// parseRebootPolicy decodes a Flowgraph node reboot_policy parameter.
func parseRebootPolicy(raw string) (RebootPolicy, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto_latest", "reboot_policy_auto_latest":
		return RebootPolicy_REBOOT_POLICY_AUTO_LATEST, nil
	case "manual", "reboot_policy_manual":
		return RebootPolicy_REBOOT_POLICY_MANUAL, nil
	case "maintenance_window", "reboot_policy_maintenance_window":
		return RebootPolicy_REBOOT_POLICY_MAINTENANCE_WINDOW, nil
	case "pinned", "reboot_policy_pinned":
		return RebootPolicy_REBOOT_POLICY_PINNED, nil
	default:
		return RebootPolicy_REBOOT_POLICY_AUTO_LATEST, errors.Errorf("unknown %s %q", RebootPolicyParameter, raw)
	}
}

// GetCapability shows the node as the Device's system. A Device keeps the
// first node of each kind, so it runs one system node however many
// Flowgraphs place one.
func (NodeType) GetCapability(_ context.Context, _ world.WorldState, node *s4wave_flowgraph.PlacedFlowgraphNode) (*s4wave_device.DeviceCapability, error) {
	return &s4wave_device.DeviceCapability{
		Kind:  s4wave_device.DeviceCapabilityKindSystem,
		Label: "System",
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: node.CapabilityID(),
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
	}, nil
}

// _ is a type assertion
var (
	_ s4wave_flowgraph.FlowgraphNodeType       = NodeType{}
	_ s4wave_flowgraph.FlowgraphNodeCapability = NodeType{}
)
