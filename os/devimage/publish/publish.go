// Package os_devimage_publish publishes the Spacewave OS development image as a
// signed release, through a Flowgraph run.
package os_devimage_publish

import (
	"context"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	configset "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	os_devimage "github.com/s4wave/spacewave/os/devimage"
	os_devimage_build "github.com/s4wave/spacewave/os/devimage/build"
	os_image_name "github.com/s4wave/spacewave/os/image/name"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release "github.com/s4wave/spacewave/os/release"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// The nodes of the Flowgraph, in the order a run reaches them. The first four are
// Steps, which connect by name; the others are the objects the run moves.
const (
	nodeBuild   = "build"
	nodeName    = "name"
	nodeSign    = "sign"
	nodePublish = "publish"
	nodeSystem  = "system"
	nodeRelease = "release"
)

// sinkPort is the input port of an object sink.
const sinkPort = "state"

// Publication describes one image to publish.
type Publication struct {
	// ReleaseKey is the os/release object to create or move.
	ReleaseKey string
	// ToolsKey is the UnixFS object holding the tools tree that os/devimage/build
	// installs.
	ToolsKey string
	// Lock pins the image's downloads.
	Lock *os_devimage.Lock
}

// SystemKey returns the key of the UnixFS object that holds the tree of the image
// the release names. A release only names its image, so this object is what keeps
// the image's blocks in the Space.
func (p *Publication) SystemKey() string {
	return p.ReleaseKey + "-system"
}

// FlowgraphKey returns the key of the Flowgraph that publishes the release. Keys
// that differ only in a slash share one, which each run first updates.
func (p *Publication) FlowgraphKey() string {
	return s4wave_flowgraph.FlowgraphTypeID + "/dev-image-" + strings.ReplaceAll(p.ReleaseKey, "/", "-")
}

// Validate checks that the publication names its objects and pins its downloads.
func (p *Publication) Validate() error {
	if p.ReleaseKey == "" || p.ToolsKey == "" {
		return errors.New("devimage: publishing needs a release key and a tools key")
	}
	return p.Lock.Validate()
}

// StartRun starts a run at runKey that builds the image, signs it as the peer of
// the Worker that runs it, and moves the release. A Sandbox started afterwards
// uses the new image on every Device that approved the signer. A build from the
// same lock and tools reuses the earlier image.
//
// Call it in a write transaction, then start or approve the run's controller.
func (p *Publication) StartRun(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	runKey, clusterKey string,
	placement *forge_worker.Placement,
) error {
	// Build the graph before changing anything.
	if err := p.Validate(); err != nil {
		return err
	}
	update, err := p.graph()
	if err != nil {
		return err
	}

	// Create the Flowgraph on the first run, and give it the current Steps.
	key := p.FlowgraphKey()
	obj, found, err := ws.GetObject(ctx, key)
	world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	if !found {
		create := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: key, Name: "Development image: " + p.ReleaseKey}
		if _, err := create.ApplyWorldOp(ctx, nil, ws, sender); err != nil {
			return err
		}
	}
	if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, ws, key, update); err != nil {
		return err
	}
	return flowgraph_run.StartRun(ctx, ws, sender, runKey, key, clusterKey, placement)
}

// graph returns the nodes and connections of the Flowgraph.
func (p *Publication) graph() (*s4wave_flowgraph.UpdateFlowgraphRequest, error) {
	// Build the image from the tools object. Equal inputs make the same image, so
	// Forge may reuse an earlier output.
	build, err := step(&os_devimage_build.Config{Lock: p.Lock}, "", os_devimage_build.OutputSystem)
	if err != nil {
		return nil, err
	}
	build.GetStep().Target.GetExec().ReuseOutputs = true
	build.GetStep().Target.Inputs = []*forge_target.Input{{
		Name:        os_devimage_build.InputTools,
		InputType:   forge_target.InputType_InputType_WORLD_OBJECT,
		WorldObject: &forge_target.InputWorldObject{ObjectKey: p.ToolsKey},
	}}

	// Name, sign and publish it.
	name, err := step(&os_image_name.Config{}, os_image_name.InputSystem, os_image_name.OutputImage)
	if err != nil {
		return nil, err
	}
	sign, err := step(&os_image_sign.Config{}, os_image_sign.InputImage, os_image_sign.OutputAuthorization)
	if err != nil {
		return nil, err
	}
	publish, err := step(&os_release_publish.Config{}, os_release_publish.InputAuthorization, os_release_publish.OutputRelease)
	if err != nil {
		return nil, err
	}

	// Connect the Steps, and store the tree and the release.
	return &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			nodeBuild:   build,
			nodeName:    name,
			nodeSign:    sign,
			nodePublish: publish,
			nodeSystem:  sink(p.SystemKey(), unixfs_world.FSNodeTypeID),
			nodeRelease: sink(p.ReleaseKey, os_release.ReleaseTypeID),
		},
		SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			"stored":    connect(nodeBuild, os_devimage_build.OutputSystem, nodeSystem, sinkPort),
			"built":     connect(nodeBuild, os_devimage_build.OutputSystem, nodeName, os_image_name.InputSystem),
			"named":     connect(nodeName, os_image_name.OutputImage, nodeSign, os_image_sign.InputImage),
			"signed":    connect(nodeSign, os_image_sign.OutputAuthorization, nodePublish, os_release_publish.InputAuthorization),
			"published": connect(nodePublish, os_release_publish.OutputRelease, nodeRelease, sinkPort),
		},
	}, nil
}

// stepConfig is the configuration of a Step's controller.
type stepConfig interface {
	config.Config
	// MarshalJSON encodes the controller configuration as JSON.
	MarshalJSON() ([]byte, error)
}

// step returns a Step that runs the controller of conf, with an output port for
// its output and, unless input is empty, an input port.
func step(conf stepConfig, input, output string) (*s4wave_flowgraph.FlowgraphNode, error) {
	// Encode the configuration.
	data, err := conf.MarshalJSON()
	if err != nil {
		return nil, err
	}
	node := &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Target: &forge_target.Target{
			Outputs: []*forge_target.Output{{Name: output, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: output}},
			Exec:    &forge_target.Exec{Controller: &configset.ControllerConfig{Id: conf.GetConfigID(), Rev: 1, Config: data}},
		}}},
		Ports: []*s4wave_flowgraph.FlowgraphPort{
			port(output, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
		},
	}

	// Let the Step before it activate it.
	if input != "" {
		node.Ports = append(node.Ports, port(input, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT))
	}
	return node, nil
}

// sink returns a node that stores what reaches it as the object key of typeID.
func sink(key, typeID string) *s4wave_flowgraph.FlowgraphNode {
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId:     s4wave_flowgraph.ObjectSinkNodeTypeID,
		ObjectKey:  key,
		Parameters: map[string]string{s4wave_flowgraph.ObjectSinkTypeParameter: typeID},
		Ports: []*s4wave_flowgraph.FlowgraphPort{
			port(sinkPort, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
		},
	}
}

// port returns an activation port.
func port(name string, direction s4wave_flowgraph.FlowgraphPortDirection) *s4wave_flowgraph.FlowgraphPort {
	return &s4wave_flowgraph.FlowgraphPort{Name: name, Direction: direction, TypeId: "activation"}
}

// connect returns a connection from an output port to an input port.
func connect(outNode, outPort, inNode, inPort string) *s4wave_flowgraph.FlowgraphConnection {
	return &s4wave_flowgraph.FlowgraphConnection{OutputNode: outNode, OutputPort: outPort, InputNode: inNode, InputPort: inPort}
}
