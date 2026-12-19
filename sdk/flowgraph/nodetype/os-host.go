package flowgraph_nodetype

import (
	"context"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/oshost"
	"github.com/s4wave/spacewave/db/world"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// osHostEntry identifies the controller entry an OS Host node compiles to.
const osHostEntry = "os-host"

// osHost serves the Space-scoped Linux OS services (WorkspaceAuthoringService,
// OSSourcesService, OSBuildService) on its Device's Session bus when local
// DevicePolicy permits os-host and Bubblewrap plus all verified toolroots are
// present on the host.
type osHost struct {
	// probe overrides oshost.CurrentReadiness in isolated unit tests when non-nil.
	probe func() oshost.HostReadiness
}

// readiness returns the local host OS readiness summary using probe when configured.
func (n osHost) readiness() oshost.HostReadiness {
	if n.probe != nil {
		return n.probe()
	}
	return oshost.CurrentReadiness()
}

// GetDisplayName returns the name shown for the node type.
func (osHost) GetDisplayName() string {
	return "OS Host"
}

// GetPorts returns no ports, since clients reach OS services through the Device resource.
func (osHost) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return nil
}

// GetConfigIDs returns the os-host controller config ID.
func (osHost) GetConfigIDs() []string {
	return []string{oshost.ConfigID}
}

// Compile validates local OS host readiness (Bubblewrap + verified toolroots)
// and emits the os-host controller config for the Space holding node.
func (n osHost) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	// Require a valid Space ID on the placed node before checking local readiness.
	var spaceID string
	if node != nil {
		spaceID = strings.TrimSpace(node.SpaceID)
	}
	if _, err := s4wave_device.OSServicesProtocolID(spaceID); err != nil {
		return nil, err
	}

	// Fail closed when Linux Bubblewrap or required verified toolroots are absent.
	readiness := n.readiness()
	if !readiness.Ready() {
		detail := strings.TrimSpace(readiness.ReadinessDetail)
		if detail == "" {
			detail = "local host is not configured with Bubblewrap and verified OS toolroots"
		}
		return nil, errors.Errorf("os-host unavailable: %s", detail)
	}
	return map[string]config.Config{
		osHostEntry: &oshost.Config{SpaceId: spaceID},
	}, nil
}

// GetCapability returns the DeviceCapability advertising verified OS host
// readiness and its Space-scoped Bifrost protocol ID.
func (n osHost) GetCapability(
	_ context.Context,
	_ world.WorldState,
	node *s4wave_flowgraph.PlacedFlowgraphNode,
) (*s4wave_device.DeviceCapability, error) {
	// Compute the Space-scoped protocol ID and current verified readiness summary.
	var spaceID string
	if node != nil {
		spaceID = strings.TrimSpace(node.SpaceID)
	}
	protoID, err := s4wave_device.OSServicesProtocolID(spaceID)
	if err != nil {
		return nil, err
	}
	readiness := n.readiness()
	if !readiness.Ready() {
		detail := strings.TrimSpace(readiness.ReadinessDetail)
		if detail == "" {
			detail = "local host is not configured with Bubblewrap and verified OS toolroots"
		}
		return nil, errors.Errorf("os-host unavailable: %s", detail)
	}

	return &s4wave_device.DeviceCapability{
		Kind:  s4wave_device.DeviceCapabilityKindOSHost,
		Label: "OS Host",
		Link: &s4wave_device.DeviceCapabilityLink{
			ProtocolId: string(protoID),
		},
		Policy: &s4wave_device.DeviceCapabilityPolicy{
			LocalPolicyRef: node.CapabilityID(),
			LocalState:     s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
			GrantState:     s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
		},
		OsHost: readiness.ToProto(spaceID),
	}, nil
}

// _ is a type assertion.
var (
	_ s4wave_flowgraph.FlowgraphNodeType       = osHost{}
	_ s4wave_flowgraph.FlowgraphNodeCapability = osHost{}
)
