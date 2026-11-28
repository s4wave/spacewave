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
	// NodeConvert converts the splat to GLB.
	NodeConvert = "convert"
	// NodeSplat is the object sink the converted splat is stored in.
	NodeSplat = "splat"
)

// sinkPort is the input port of the splat object sink.
const sinkPort = "state"

// Capture describes a capture Flowgraph, which turns a room video into a
// splat in four Steps: frames, poses, train and convert. Each Step's output
// becomes the next Step's input, and a run keeps every output, so a failed
// Step runs again from the outputs before it. The convert Step's output is
// committed to the splat object when the run routes it, once.
type Capture struct {
	// Images names each Step's image.
	Images Images
	// VideoKey is the World object holding the video: a UnixFS directory with
	// the video as VideoFile.
	VideoKey string
	// SplatKey is the World object the run stores the splat in, a UnixFS
	// directory with the splat as SceneFile. The run creates it, and refuses
	// to write an existing object of another type.
	SplatKey string
	// DeviceKey is the Device every Step is placed on. Its Forge Worker must
	// offer a graphics card for the train Step.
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

// Graph returns the capture Flowgraph's nodes, connections and placements as
// an update that sets them in an empty Flowgraph.
func (c *Capture) Graph() (*s4wave_flowgraph.UpdateFlowgraphRequest, error) {
	// Build the frames Step, which reads the video object.
	frames, err := c.step(FramesConfig(c.Images.Frames, c.FramesPerSecond), OutputFrames, "")
	if err != nil {
		return nil, err
	}
	frames.Step.Target.Inputs = []*forge_target.Input{{
		Name:        InputVideo,
		InputType:   forge_target.InputType_InputType_WORLD_OBJECT,
		WorldObject: &forge_target.InputWorldObject{ObjectKey: c.VideoKey},
	}}

	// Build the Steps that each read the output before it.
	poses, err := c.step(PosesConfig(c.Images.Poses), InputPoses, InputFrames)
	if err != nil {
		return nil, err
	}
	train, err := c.step(TrainConfig(c.Images.Train, c.TrainSteps), OutputSplat, InputPoses)
	if err != nil {
		return nil, err
	}
	convert, err := c.step(ConvertConfig(c.Images.Convert), OutputScene, InputSplat)
	if err != nil {
		return nil, err
	}

	// Store the converted splat as a UnixFS directory object.
	splat := &s4wave_flowgraph.FlowgraphNode{
		TypeId:     s4wave_flowgraph.ObjectSinkNodeTypeID,
		ObjectKey:  c.SplatKey,
		Parameters: map[string]string{s4wave_flowgraph.ObjectSinkTypeParameter: unixfs_world.FSNodeTypeID},
		Ports:      []*s4wave_flowgraph.FlowgraphPort{port(sinkPort, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)},
	}

	// Place every Step on the Device, so the frames and poses stay on its
	// disk on their way to the card.
	placements := make(map[string]*s4wave_flowgraph.FlowgraphPlacements, 4)
	for _, id := range []string{NodeFrames, NodePoses, NodeTrain, NodeConvert} {
		placements[id] = &s4wave_flowgraph.FlowgraphPlacements{Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
			Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
			ObjectKey: c.DeviceKey,
		}}}
	}
	return &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			NodeFrames: frames, NodePoses: poses, NodeTrain: train, NodeConvert: convert, NodeSplat: splat,
		},
		SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			NodeFrames:  connect(NodeFrames, OutputFrames, NodePoses, InputFrames),
			NodePoses:   connect(NodePoses, InputPoses, NodeTrain, InputPoses),
			NodeTrain:   connect(NodeTrain, OutputSplat, NodeConvert, InputSplat),
			NodeConvert: connect(NodeConvert, OutputScene, NodeSplat, sinkPort),
		},
		SetPlacements: placements,
	}, nil
}

// step returns a Step node running the Docker config, with an output port
// for its one output and, when input is set, an input port that receives the
// Step before it.
func (c *Capture) step(conf *forge_lib_docker.Config, output, input string) (*s4wave_flowgraph.FlowgraphNode, error) {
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
		Step: &s4wave_flowgraph.FlowgraphStep{Target: &forge_target.Target{
			Outputs: []*forge_target.Output{{Name: output, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: output}},
			Exec: &forge_target.Exec{
				Controller: &configset_proto.ControllerConfig{Id: forge_lib_docker.ControllerID, Rev: 1, Config: data},
			},
		}},
		Ports: []*s4wave_flowgraph.FlowgraphPort{port(output, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)},
	}
	if input != "" {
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
