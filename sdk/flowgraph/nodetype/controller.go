package flowgraph_nodetype

import (
	"context"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	space_world_replica "github.com/s4wave/spacewave/core/space/world/replica"
	os_system "github.com/s4wave/spacewave/os/system"
	alarm_watch "github.com/s4wave/spacewave/sdk/alarm/watch"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_sandbox_flowgraph "github.com/s4wave/spacewave/sdk/sandbox/flowgraph"
	s4wave_poserecorder "github.com/s4wave/spacewave/sdk/scene/poserecorder"
	s4wave_tagdetector "github.com/s4wave/spacewave/sdk/scene/tagdetector"
	s4wave_timeline_displaywall "github.com/s4wave/spacewave/sdk/timeline/displaywall"
	s4wave_timeline_dronefollower "github.com/s4wave/spacewave/sdk/timeline/dronefollower"
	s4wave_timeline_dronesim "github.com/s4wave/spacewave/sdk/timeline/dronesim"
	s4wave_timeline_lighting "github.com/s4wave/spacewave/sdk/timeline/lighting"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	unixfs_linkedfolder "github.com/s4wave/spacewave/sdk/unixfs/linkedfolder"
)

// ControllerID identifies the core node type controller.
const ControllerID = "spacewave/flowgraph/nodetype"

// Version is the controller version.
var Version = controller.MustParseVersion("0.0.1")

// Controller resolves LookupFlowgraphNodeType for built-in node types.
type Controller struct {
	// types contains the core node types by type ID.
	types map[string]s4wave_flowgraph.FlowgraphNodeType
}

// NewController constructs the core node type controller.
func NewController() *Controller {
	return &Controller{
		types: map[string]s4wave_flowgraph.FlowgraphNodeType{
			s4wave_flowgraph.TCPPortNodeTypeID:       tcpPort{},
			s4wave_flowgraph.LocalPortNodeTypeID:     localPort{},
			s4wave_flowgraph.CheckoutRootNodeTypeID:  checkoutRoot{},
			s4wave_flowgraph.CameraNodeTypeID:        camera{},
			s4wave_flowgraph.TrackRelayNodeTypeID:    trackRelay{},
			s4wave_flowgraph.DisplayNodeTypeID:       display{},
			s4wave_flowgraph.RemoteShellNodeTypeID:   remoteShell{},
			s4wave_flowgraph.SshClientNodeTypeID:     sshClient{},
			s4wave_flowgraph.ForgeWorkerNodeTypeID:   forgeWorker{},
			s4wave_flowgraph.OSHostNodeTypeID:        osHost{},
			s4wave_flowgraph.PaperNodeTypeID:         paperEquipment{},
			s4wave_flowgraph.EventSourceNodeTypeID:   eventSource{},
			s4wave_flowgraph.ObjectSinkNodeTypeID:    objectSink{},
			alarm_watch.NodeTypeID:                   alarm_watch.NodeType{},
			space_world_replica.NodeTypeID:           space_world_replica.NodeType{},
			unixfs_linkedfolder.NodeTypeID:           unixfs_linkedfolder.NodeType{},
			os_system.NodeTypeID:                     os_system.NodeType{},
			s4wave_tagdetector.NodeTypeID:            s4wave_tagdetector.NodeType{},
			s4wave_poserecorder.NodeTypeID:           s4wave_poserecorder.NodeType{},
			s4wave_timeline_dronefollower.NodeTypeID: s4wave_timeline_dronefollower.NodeType{},
			s4wave_timeline_dronesim.NodeTypeID:      s4wave_timeline_dronesim.NodeType{},
			s4wave_timeline_displaywall.NodeTypeID:   s4wave_timeline_displaywall.NodeType{},
			s4wave_timeline_lighting.NodeTypeID:      s4wave_timeline_lighting.NodeType{},
			s4wave_timeline_runner.NodeTypeID:        s4wave_timeline_runner.NodeType{},
			s4wave_sandbox_flowgraph.NodeTypeID:      s4wave_sandbox_flowgraph.NodeType{},
		},
	}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "core Flowgraph node types")
}

// Execute returns immediately, since the controller only handles directives.
func (c *Controller) Execute(ctx context.Context) error {
	return nil
}

// HandleDirective resolves a LookupFlowgraphNodeType for a core node type.
func (c *Controller) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Resolve only lookups for a core node type.
	dir, ok := di.GetDirective().(s4wave_flowgraph.LookupFlowgraphNodeType)
	if !ok {
		return nil, nil
	}
	nodeType, found := c.types[dir.LookupFlowgraphNodeTypeID()]
	if !found {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]s4wave_flowgraph.LookupFlowgraphNodeTypeValue{nodeType}), nil)
}

// Close releases the controller.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
