package s4wave_scene_capture

import (
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
	forge_target "github.com/s4wave/spacewave/forge/target"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// Node IDs of the capture Flowgraph, in the order its run reaches them.
const (
	// NodeFrames decodes the video into frames.
	NodeFrames = "frames"
	// NodePoses finds each frame's camera.
	NodePoses = "poses"
	// NodeTrain trains the splat on a graphics card.
	NodeTrain = "train"
	// NodeTile turns the splat into a tileset.
	NodeTile = "tile"
	// NodeSplat is the object sink the tiled splat is stored in.
	NodeSplat = "splat"
)

// sinkPort is the input port of the splat object sink.
const sinkPort = "state"

// Capture describes a capture Flowgraph, which turns a source file into a
// splat through a chain of Steps. A video runs four: frames, poses, train
// and tile. A splat file, one of SplatFormats, runs tile alone. The first
// Step reads the source object, each Step's output becomes the next Step's
// input, and a run keeps every output, so a failed Step runs again from the
// outputs before it. The tile Step's output is committed to the splat object
// when the run routes it, once.
type Capture struct {
	// Images names each Step's image.
	Images Images
	// SourceKey is the World object holding the source file: a UnixFS
	// directory with the file as SourceFile.
	SourceKey string
	// SourceFile is the source file's name in SourceKey, as SourceFile
	// returns it: VideoFile for a video, or a splat file's name.
	SourceFile string
	// SplatKey is the World object the run stores the splat in, a UnixFS
	// directory with the splat's tileset as SceneFile. The run creates it,
	// and refuses to write an existing object of another type.
	SplatKey string
	// DeviceKey is the Device every Step is placed on. Its Forge Worker must
	// offer a graphics card for a video's train Step.
	DeviceKey string
	// FramesPerSecond is how many frames the frames Step takes from each
	// second of video.
	FramesPerSecond uint32
	// TrainSteps is the number of training steps.
	TrainSteps uint32
	// Docker adjusts each Step's Docker config before it is stored, such as
	// to name the Worker's Docker CLI. Nil leaves the configs as built.
	Docker func(*forge_lib_docker.Config)
}

// link is one Step of the chain: its node ID, Docker config, output, and the
// input that receives the source object or the output before it.
type link struct {
	id     string
	conf   *forge_lib_docker.Config
	output string
	input  string
}

// chain returns the Steps the source file runs through, in run order.
func (c *Capture) chain() []link {
	// A splat file only needs tiling.
	if c.SourceFile != VideoFile {
		return []link{{NodeTile, TileConfig(c.Images.Tile, c.SourceFile), OutputScene, InputSplat}}
	}
	return []link{
		{NodeFrames, FramesConfig(c.Images.Frames, c.FramesPerSecond), OutputFrames, InputVideo},
		{NodePoses, PosesConfig(c.Images.Poses), InputPoses, InputFrames},
		{NodeTrain, TrainConfig(c.Images.Train, c.TrainSteps), OutputSplat, InputPoses},
		{NodeTile, TileConfig(c.Images.Tile, SplatFile), OutputScene, InputSplat},
	}
}

// Graph returns the capture Flowgraph's nodes, connections and placements as
// an update that sets them in an empty Flowgraph.
func (c *Capture) Graph() (*s4wave_flowgraph.UpdateFlowgraphRequest, error) {
	// Store the tiled splat as a UnixFS directory object.
	update := &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{NodeSplat: {
			TypeId:     s4wave_flowgraph.ObjectSinkNodeTypeID,
			ObjectKey:  c.SplatKey,
			Parameters: map[string]string{s4wave_flowgraph.ObjectSinkTypeParameter: unixfs_world.FSNodeTypeID},
			Ports:      []*s4wave_flowgraph.FlowgraphPort{port(sinkPort, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)},
		}},
		SetConnections: make(map[string]*s4wave_flowgraph.FlowgraphConnection),
		SetPlacements:  make(map[string]*s4wave_flowgraph.FlowgraphPlacements),
	}

	// Build each Step, reading the source object or the Step before it, and
	// place it on the Device, so the frames and poses stay on its disk on
	// their way to the card.
	steps := c.chain()
	for i, s := range steps {
		node, err := c.step(s.conf, s.output, s.input, i > 0)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			node.GetStep().Target.Inputs = []*forge_target.Input{{
				Name:        s.input,
				InputType:   forge_target.InputType_InputType_WORLD_OBJECT,
				WorldObject: &forge_target.InputWorldObject{ObjectKey: c.SourceKey},
			}}
		} else {
			prev := steps[i-1]
			update.SetConnections[prev.id] = connect(prev.id, prev.output, s.id, s.input)
		}
		update.SetNodes[s.id] = node
		update.SetPlacements[s.id] = &s4wave_flowgraph.FlowgraphPlacements{Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
			Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
			ObjectKey: c.DeviceKey,
		}}}
	}

	// Route the last Step's output to the splat object.
	last := steps[len(steps)-1]
	update.SetConnections[last.id] = connect(last.id, last.output, NodeSplat, sinkPort)
	return update, nil
}

// step returns a Step node running the Docker config, with an output port
// for its one output and, when linked, an input port named input that
// receives the Step before it.
func (c *Capture) step(conf *forge_lib_docker.Config, output, input string, linked bool) (*s4wave_flowgraph.FlowgraphNode, error) {
	// Adjust and encode the Step's Docker config.
	if c.Docker != nil {
		c.Docker(conf)
	}
	data, err := conf.MarshalJSON()
	if err != nil {
		return nil, err
	}
	node := &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Target: &forge_target.Target{
			Outputs: []*forge_target.Output{{Name: output, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: output}},
			Exec: &forge_target.Exec{
				Controller: &configset_proto.ControllerConfig{Id: forge_lib_docker.ControllerID, Rev: 1, Config: data},
			},
		}}},
		Ports: []*s4wave_flowgraph.FlowgraphPort{port(output, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)},
	}
	if linked {
		node.Ports = append(node.Ports, port(input, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT))
	}
	return node, nil
}

// port returns an activation port.
func port(name string, direction s4wave_flowgraph.FlowgraphPortDirection) *s4wave_flowgraph.FlowgraphPort {
	return &s4wave_flowgraph.FlowgraphPort{Name: name, Direction: direction, TypeId: "activation"}
}

// connect returns a connection from an output port to an input port.
func connect(outNode, outPort, inNode, inPort string) *s4wave_flowgraph.FlowgraphConnection {
	return &s4wave_flowgraph.FlowgraphConnection{OutputNode: outNode, OutputPort: outPort, InputNode: inNode, InputPort: inPort}
}
