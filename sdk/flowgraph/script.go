package s4wave_flowgraph

import (
	"strings"

	configset "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/fastjson"
	forge_target "github.com/s4wave/spacewave/forge/target"
)

const (
	// ScriptCommandParam stores the shell or script command bound to a script Step.
	ScriptCommandParam = "script.command"
	// ScriptRepoParam stores the optional repository object key for a script Step.
	ScriptRepoParam = "script.repo"
	// ScriptRevisionParam stores the pinned repository revision for a script Step.
	ScriptRevisionParam = "script.revision"
	// ScriptOutputFormatParam names how structured output is parsed (e.g. "json").
	ScriptOutputFormatParam = "script.output_format"
	// ScriptHelpParam carries operator-authored help text for a script Step.
	ScriptHelpParam = "script.help"
	// ScriptSampleArgsParam records sample arguments shown in the operation Help.
	ScriptSampleArgsParam = "script.sample_args"
	// ScriptExecControllerID is the Forge exec controller ID for bound scripts.
	ScriptExecControllerID = "space-exec/script-run"
	// ScriptResultPortName is the structured output port of a script Step.
	ScriptResultPortName = "result"
	// ScriptLogsPortName is the text log output port of a script Step.
	ScriptLogsPortName = "logs"
)

// ScriptBindingSpec describes a script bound as a reusable Flowgraph Step.
type ScriptBindingSpec struct {
	// Command is the exact command line executed by the Step.
	Command string
	// RepoObjectKey is an optional repository object key the script runs against.
	RepoObjectKey string
	// Revision is an optional pinned revision or commit identifier.
	Revision string
	// OutputFormat names the structured output format (defaults to "json").
	OutputFormat string
	// Help describes the script's arguments, expected output, and failure hints.
	Help string
	// SampleArgs documents an example invocation.
	SampleArgs string
}

// NewScriptStepNode constructs a FlowgraphNode that binds a script command to a
// graph with typed input, structured output ("result"), and text log ("logs") ports.
func NewScriptStepNode(spec ScriptBindingSpec) *FlowgraphNode {
	// Build normalized script parameters and default structured format.
	format := spec.OutputFormat
	if format == "" {
		format = "json"
	}
	params := map[string]string{
		ScriptCommandParam:      spec.Command,
		ScriptOutputFormatParam: format,
	}
	if spec.RepoObjectKey != "" {
		params[ScriptRepoParam] = spec.RepoObjectKey
	}
	if spec.Revision != "" {
		params[ScriptRevisionParam] = spec.Revision
	}
	if spec.Help != "" {
		params[ScriptHelpParam] = spec.Help
	}
	if spec.SampleArgs != "" {
		params[ScriptSampleArgsParam] = spec.SampleArgs
	}

	// Wire the Forge target config with both structured result and text log outputs.
	cfgJSON := []byte(`{"command":` + quoteJSONString(spec.Command) + `,"output_format":` + quoteJSONString(format) + `,"revision":` + quoteJSONString(spec.Revision) + `}`)
	return &FlowgraphNode{
		TypeId:     StepNodeTypeID,
		ObjectKey:  spec.RepoObjectKey,
		Parameters: params,
		Ports: []*FlowgraphPort{
			activationPort("in", FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
			activationPort(ScriptResultPortName, FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
			{
				Name:      ScriptLogsPortName,
				Direction: FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
				TypeId:    "text/log",
			},
		},
		StepPresence: &FlowgraphNode_Step{
			Step: &FlowgraphStep{
				Target: &forge_target.Target{
					Inputs: []*forge_target.Input{{
						Name:      "in",
						InputType: forge_target.InputType_InputType_ALIAS,
						Alias:     "in",
					}},
					Outputs: []*forge_target.Output{
						{Name: ScriptResultPortName, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: ScriptResultPortName},
						{Name: ScriptLogsPortName, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: ScriptLogsPortName},
					},
					Exec: &forge_target.Exec{
						Controller: &configset.ControllerConfig{
							Id:     ScriptExecControllerID,
							Rev:    1,
							Config: cfgJSON,
						},
					},
				},
			},
		},
	}
}

// AttemptArtifact holds raw text logs and structured output bytes captured for
// one Forge Task execution.
type AttemptArtifact struct {
	// TextLog holds the human-readable stdout/stderr log lines.
	TextLog string
	// StructuredBytes holds the structured output payload, if produced.
	StructuredBytes []byte
	// FailureReason holds an explicit failure diagnostic when the attempt failed.
	FailureReason string
}

// AttemptOutputComparison compares text logs against structured output for one
// labeled Step attempt, preserving attempt number and graph revision across retries.
type AttemptOutputComparison struct {
	// Attempt is the 1-based attempt number within the run.
	Attempt uint32
	// FlowgraphRevision is the graph revision that executed this attempt.
	FlowgraphRevision uint64
	// PreparedRevisionID is the prepared revision ID, if any.
	PreparedRevisionID string
	// Label is the stable human-readable identifier ("Attempt #1 (rev 3)").
	Label string
	// TaskKey is the Forge Task key for this attempt.
	TaskKey string
	// OutputPort is the chosen output port when succeeded.
	OutputPort string
	// Succeeded is true when the attempt completed without failure.
	Succeeded bool
	// TextLog holds the captured text log output.
	TextLog string
	// StructuredOutput holds the parsed fastjson.Value when valid JSON was emitted.
	StructuredOutput *fastjson.Value
	// StructuredRaw holds the raw structured payload text.
	StructuredRaw string
	// ParseError explains why StructuredBytes could not be parsed as structured JSON.
	ParseError string
	// FailureReason explains why this attempt failed, if it failed.
	FailureReason string
	// HelpAvailable is true so UI/CLI callers can open operation Help from any failure.
	HelpAvailable bool
}

// CompareScriptAttempts projects every activation of nodeID in run into a
// labeled AttemptOutputComparison, keeping earlier succeeded results intact
// and clearly labeled by attempt and revision even when a later attempt fails.
func CompareScriptAttempts(
	run *FlowgraphRun,
	nodeID string,
	artifacts map[string]AttemptArtifact,
) []AttemptOutputComparison {
	// Index paused branch reasons by node so failed attempts carry their diagnostic.
	pausedReason := ""
	if run.GetPausedNode() == nodeID && run.GetPauseReason() != "" {
		pausedReason = run.GetPauseReason()
	}
	for _, branch := range run.GetPausedBranches() {
		if branch.GetNodeId() == nodeID && branch.GetReason() != "" {
			pausedReason = branch.GetReason()
			break
		}
	}

	// Build one labeled comparison record per activation in chronological order.
	var out []AttemptOutputComparison
	var seq uint32
	for _, act := range run.GetActivations() {
		if act.GetNodeId() != nodeID {
			continue
		}
		seq++
		attemptNum := act.GetAttempt()
		if attemptNum == 0 {
			attemptNum = seq
		}
		rev := act.GetFlowgraphRevision()
		if rev == 0 {
			rev = run.GetFlowgraphRevision()
		}
		art := artifacts[act.GetTaskKey()]
		failReason := art.FailureReason
		succeeded := act.GetDone() && act.GetOutput() != "" && failReason == ""
		if !succeeded && failReason == "" && act.GetDone() && act.GetOutput() == "" {
			failReason = pausedReason
		}

		// Parse structured output with fastjson without discarding text logs on parse failure.
		var parsed *fastjson.Value
		parseErr := ""
		raw := strings.TrimSpace(string(art.StructuredBytes))
		if raw != "" {
			v, err := fastjson.Parse(raw)
			if err != nil {
				parseErr = "invalid structured output: " + err.Error()
			} else {
				parsed = v
			}
		}

		label := "Attempt #" + uint64String(uint64(attemptNum))
		if rev > 0 {
			label += " (rev " + uint64String(rev) + ")"
		}
		out = append(out, AttemptOutputComparison{
			Attempt:            attemptNum,
			FlowgraphRevision:  rev,
			PreparedRevisionID: act.GetPreparedRevisionId(),
			Label:              label,
			TaskKey:            act.GetTaskKey(),
			OutputPort:         act.GetOutput(),
			Succeeded:          succeeded,
			TextLog:            art.TextLog,
			StructuredOutput:   parsed,
			StructuredRaw:      raw,
			ParseError:         parseErr,
			FailureReason:      failReason,
			HelpAvailable:      true,
		})
	}
	return out
}

// quoteJSONString encodes s as an RFC 8259 JSON string literal without encoding/json.
func quoteJSONString(s string) string {
	// Escape JSON delimiters and control bytes as RFC 8259 sequences.
	const hex = "0123456789abcdef"
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteString(`\u00`)
				b.WriteByte(hex[(r>>4)&0xf])
				b.WriteByte(hex[r&0xf])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
