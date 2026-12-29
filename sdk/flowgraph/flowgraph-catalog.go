package s4wave_flowgraph

import (
	"context"

	configset "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/s4wave/spacewave/db/tx"
	forge_target "github.com/s4wave/spacewave/forge/target"
)

const (
	// activationTypeID is the port type that carries an event or a Step's output.
	activationTypeID = "activation"
	// driveTypeID is the World type of a Drive, which holds files.
	driveTypeID = "unixfs/fs-node"
)

// readCatalog lists what a person may add to the graph at key: node templates
// for the operations and object nodes every build runs, then one for each core
// service type this process compiles, and the presets a graph may start from.
// The lookups go through the granting mount and start no plugin.
func (r *FlowgraphResource) readCatalog(ctx context.Context) (*GetFlowgraphCatalogResponse, error) {
	// List the nodes the run controller handles itself. A sink must name the
	// object it writes, so its template names one of this graph's own.
	sink := driveSinkNode()
	sink.ObjectKey = r.key + "/result"
	templates := []*FlowgraphNodeTemplate{
		{Name: "Event source", Description: "Starts work when its object changes", Node: eventSourceNode()},
		{Name: "Object sink", Description: "Keeps the newest result in an object", Node: sink},
		{Name: "Read changed file", Description: "Reads the file an event names", Node: readFileNode()},
		{Name: "Pack a Drive", Description: "Writes its input as a file named latest in a new Drive", Node: packDriveNode()},
		{Name: "Subgraph", Description: "Runs another Flowgraph as one Step", Node: subgraphNode()},
		{Name: "Script command", Description: "Runs a script and compares text logs with structured output", Node: NewScriptStepNode(ScriptBindingSpec{Command: "echo '{}'"})},
	}

	// Add each core service type a controller here supplies, with its ports.
	for _, typeID := range CoreNodeTypeIDs() {
		if typeID == StepNodeTypeID || typeID == EventSourceNodeTypeID || typeID == ObjectSinkNodeTypeID || r.bus == nil {
			continue
		}
		nodeType, err := ExObserveFlowgraphNodeType(ctx, r.bus, r.engineID, typeID)
		if err != nil {
			return nil, err
		}
		if nodeType == nil {
			continue
		}
		templates = append(templates, &FlowgraphNodeTemplate{
			Name: nodeType.GetDisplayName(),
			Node: &FlowgraphNode{TypeId: typeID, Ports: nodeType.GetPorts()},
		})
	}
	return &GetFlowgraphCatalogResponse{Templates: templates, Presets: FlowgraphPresets(r.key)}, nil
}

// GetFlowgraphCatalog lists the node templates and presets for this graph.
func (r *FlowgraphResource) GetFlowgraphCatalog(ctx context.Context, _ *GetFlowgraphCatalogRequest) (*GetFlowgraphCatalogResponse, error) {
	if r.ws.GetReadOnly() || r.engine == nil {
		return nil, tx.ErrNotWrite
	}
	return r.readCatalog(ctx)
}

// FlowgraphPresets returns the starting points for the graph at graphKey. Each
// is an ordinary edit, so a graph started from one stays editable like any
// other. A preset names no object or Device of the Space: the person binds
// those after the nodes land.
func FlowgraphPresets(graphKey string) []*FlowgraphPreset {
	// Keep the newest version of whichever file in a Drive changed last.
	sink := driveSinkNode()
	sink.ObjectKey = graphKey + "/latest"
	latest := &FlowgraphPreset{
		Id:          "latest-file",
		Name:        "Keep the latest file",
		Description: "Copies each changed file of a Drive to a second Drive",
		Edit: &UpdateFlowgraphRequest{
			SetNodes: map[string]*FlowgraphNode{
				"files": eventSourceNode(), "read": readFileNode(), "pack": packDriveNode(), "latest": sink,
			},
			SetConnections: map[string]*FlowgraphConnection{
				"files-read":  {OutputNode: "files", OutputPort: "event", InputNode: "read", InputPort: "in"},
				"read-pack":   {OutputNode: "read", OutputPort: "doc", InputNode: "pack", InputPort: "doc"},
				"pack-latest": {OutputNode: "pack", OutputPort: "drive", InputNode: "latest", InputPort: "state"},
			},
		},
	}
	return []*FlowgraphPreset{latest}
}

// eventSourceNode returns an event source that is not bound to an object yet.
func eventSourceNode() *FlowgraphNode {
	return &FlowgraphNode{TypeId: EventSourceNodeTypeID, Ports: []*FlowgraphPort{activationPort("event", FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)}}
}

// driveSinkNode returns an object sink that writes a Drive.
func driveSinkNode() *FlowgraphNode {
	return &FlowgraphNode{
		TypeId:     ObjectSinkNodeTypeID,
		Parameters: map[string]string{ObjectSinkTypeParameter: driveTypeID},
		Ports:      []*FlowgraphPort{activationPort("state", FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)},
	}
}

// readFileNode returns a Step that reads the file its arrival key names.
func readFileNode() *FlowgraphNode {
	return codeStepNode("in", "doc", true, "space-exec/unixfs-extract-file", `{"input":"in","output":"doc"}`)
}

// packDriveNode returns a Step that packs its input into a new Drive.
func packDriveNode() *FlowgraphNode {
	return codeStepNode("doc", "drive", false, "space-exec/unixfs-pack", `{"files":{"latest":"doc"},"output":"drive"}`)
}

// subgraphNode returns a Step that runs a Flowgraph the person names, passing
// its input to the inner input of the same name.
func subgraphNode() *FlowgraphNode {
	return &FlowgraphNode{
		TypeId: StepNodeTypeID,
		Ports: []*FlowgraphPort{
			activationPort("in", FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
			activationPort("out", FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
		},
		StepPresence: &FlowgraphNode_Step{Step: &FlowgraphStep{}},
	}
}

// codeStepNode returns a Step with one input and one output that runs the
// execution controller configID with the JSON config.
func codeStepNode(input, output string, keyed bool, configID, config string) *FlowgraphNode {
	return &FlowgraphNode{
		TypeId: StepNodeTypeID,
		Ports: []*FlowgraphPort{
			activationPort(input, FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
			activationPort(output, FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
		},
		StepPresence: &FlowgraphNode_Step{Step: &FlowgraphStep{Keyed: keyed, Target: &forge_target.Target{
			Outputs: []*forge_target.Output{{Name: output, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: output}},
			Exec:    &forge_target.Exec{Controller: &configset.ControllerConfig{Id: configID, Config: []byte(config)}},
		}}},
	}
}

// activationPort returns a port that carries activations.
func activationPort(name string, direction FlowgraphPortDirection) *FlowgraphPort {
	return &FlowgraphPort{Name: name, Direction: direction, TypeId: activationTypeID}
}
