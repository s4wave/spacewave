package s4wave_flowgraph

import (
	"maps"
	"slices"
)

// PortHelp documents one input or output port in an operation's Help view.
type PortHelp struct {
	// Name is the port identifier.
	Name string `json:"name"`
	// Direction is "input" or "output".
	Direction string `json:"direction"`
	// TypeID is the port's typed data contract.
	TypeID string `json:"typeId"`
}

// ParamHelp documents one parameter key and its purpose.
type ParamHelp struct {
	// Key is the parameter name.
	Key string `json:"key"`
	// Value is the currently configured value on the node, if any.
	Value string `json:"value,omitempty"`
	// Description explains how the operation uses the parameter.
	Description string `json:"description"`
}

// OperationHelp describes an operation's contract, ports, parameters, sample
// usage, and failure troubleshooting so users can open Help directly from a failure.
type OperationHelp struct {
	// OperationID uniquely identifies the operation or node type.
	OperationID string `json:"operationId"`
	// Title is the human-readable operation heading.
	Title string `json:"title"`
	// Summary explains what the operation does.
	Summary string `json:"summary"`
	// Inputs lists declared input ports.
	Inputs []PortHelp `json:"inputs,omitempty"`
	// Outputs lists declared output ports.
	Outputs []PortHelp `json:"outputs,omitempty"`
	// Parameters lists relevant parameters and their descriptions.
	Parameters []ParamHelp `json:"parameters,omitempty"`
	// Example shows a concrete sample invocation or configuration.
	Example string `json:"example,omitempty"`
	// Troubleshooting lists actionable checks when the operation fails.
	Troubleshooting []string `json:"troubleshooting,omitempty"`
	// DocPath optionally points to a Spacewave documentation page.
	DocPath string `json:"docPath,omitempty"`
}

// ResolveOperationHelp builds contextual OperationHelp for node so callers can
// open operation documentation directly from a failed attempt or inspector card.
func ResolveOperationHelp(node *FlowgraphNode) OperationHelp {
	// Collect declared input and output ports first.
	help := OperationHelp{
		OperationID: node.GetTypeId(),
		Title:       node.GetTypeId(),
	}
	for _, port := range node.GetPorts() {
		dir := "output"
		if port.GetDirection() == FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT {
			dir = "input"
		}
		ph := PortHelp{Name: port.GetName(), Direction: dir, TypeID: port.GetTypeId()}
		if dir == "input" {
			help.Inputs = append(help.Inputs, ph)
		} else {
			help.Outputs = append(help.Outputs, ph)
		}
	}

	// Select operation-specific summary, example, and troubleshooting hints.
	params := node.GetParameters()
	execID := node.GetStep().GetTarget().GetExec().GetController().GetId()
	switch {
	case execID == ScriptExecControllerID || params[ScriptCommandParam] != "":
		help.OperationID = ScriptExecControllerID
		help.Title = "Script command"
		help.Summary = effectDetail(params[ScriptHelpParam], "Runs a bound script command and separates human-readable text logs from structured output.")
		help.Example = effectDetail(params[ScriptSampleArgsParam], params[ScriptCommandParam])
		help.Troubleshooting = []string{
			"Inspect the attempt's text logs beside its structured output to find syntax or exit-code failures.",
			"Verify that the script emits valid " + effectDetail(params[ScriptOutputFormatParam], "json") + " on its result output port.",
			"Check that any referenced repository revision is available on the selected Forge Worker.",
		}
		help.DocPath = "developers/cli/01-cli-reference.md"
	case execID == "space-exec/unixfs-extract-file":
		help.OperationID = execID
		help.Title = "Read changed file"
		help.Summary = "Reads the file named by an arrival key from a bound Drive."
		help.Troubleshooting = []string{
			"Verify that the upstream Event source is bound to an existing Drive object.",
			"Check that the changed file path exists in the arriving Drive revision.",
		}
	case execID == "space-exec/unixfs-pack":
		help.OperationID = execID
		help.Title = "Pack a Drive"
		help.Summary = "Packs its input payload as a file in a new Drive snapshot."
		help.Troubleshooting = []string{
			"Ensure the upstream Step emitted data on the wired input port before packing.",
		}
	case execID == llmTransformConfigID:
		help.OperationID = execID
		help.Title = "Model transform"
		help.Summary = "Invokes a language or media model on the activation inputs and records metered spend."
		help.Troubleshooting = []string{
			"Verify that the model provider credentials and spend bound allow the activation.",
			"Review the prompt and output conditions when no output port is chosen.",
		}
	case node.GetStep().GetCompositeFlowgraphKey() != "":
		help.OperationID = "flowgraph/composite"
		help.Title = "Composite subgraph"
		help.Summary = "Runs the referenced child Flowgraph as one nested Step and returns its terminal output."
		help.Troubleshooting = []string{
			"Follow the causal failure path into the child Flowgraph run to inspect the failing leaf Step.",
			"Ensure the child Flowgraph exposes unconnected input ports matching this Step's inputs.",
		}
	case node.GetTypeId() == CameraNodeTypeID:
		help.Title = "Camera stream"
		help.Summary = "Publishes a live view-only frame track from a Device camera capability."
		help.Troubleshooting = []string{
			"Confirm the Device is online and its Device policy allows the camera node type.",
		}
	case node.GetTypeId() == EventSourceNodeTypeID:
		help.Title = "Event source"
		help.Summary = "Watches a bound Space object and emits an activation whenever it changes."
		help.Troubleshooting = []string{
			"Bind Object to an existing Space object before starting a standing run.",
		}
	case node.GetTypeId() == ObjectSinkNodeTypeID:
		help.Title = "Object sink"
		help.Summary = "Writes the newest Step output into the configured Space object."
		help.Troubleshooting = []string{
			"Verify that the sink object key is writable and its target type parameter matches the payload.",
		}
	default:
		help.Title = effectDetail(node.GetTypeId(), "Flowgraph operation")
		help.Summary = "Executes a Flowgraph node using its configured ports, bindings, and placement."
		help.Troubleshooting = []string{
			"Check the node's placement status and bound object availability.",
			"Review the activation Task logs for runtime errors.",
		}
	}

	// Include configured node parameters in deterministic key order.
	for _, key := range slices.Sorted(maps.Keys(params)) {
		help.Parameters = append(help.Parameters, ParamHelp{
			Key:         key,
			Value:       params[key],
			Description: describeParamKey(key),
		})
	}
	return help
}

// describeParamKey provides concise help text for known Flowgraph parameter keys.
func describeParamKey(key string) string {
	switch key {
	case ScriptCommandParam:
		return "Command line executed on each activation"
	case ScriptRepoParam:
		return "Repository object key providing the script"
	case ScriptRevisionParam:
		return "Pinned revision executed by the script"
	case ScriptOutputFormatParam:
		return "Structured output format parsed from the result port"
	case ScriptHelpParam:
		return "Operator-supplied usage and failure guidance"
	case ScriptSampleArgsParam:
		return "Sample arguments for testing the operation"
	case ObjectSinkTypeParameter:
		return "World object type written by the Object sink"
	default:
		return "Node parameter"
	}
}
