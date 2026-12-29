//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// flowgraphTraceArgs selects a node or object to trace through the CLI.
type flowgraphTraceArgs struct {
	flowgraphArgs
	nodeID string
}

// buildFlowgraphTraceCommand builds the trace subcommand for waiting node parity.
func buildFlowgraphTraceCommand() *cli.Command {
	args := &flowgraphTraceArgs{}
	flags := append(args.BuildFlags(), &cli.StringFlag{
		Name:        "node",
		Usage:       "Flowgraph node ID to trace within --flowgraph",
		Destination: &args.nodeID,
	})
	return &cli.Command{
		Name:      "trace",
		Usage:     "trace a Flowgraph node or World object, showing unmet requirements, evidence, first missing link, and action permissions",
		ArgsUsage: "[<object-key>]",
		Flags:     flags,
		Action:    args.Run,
	}
}

// Run resolves the requested node or object and prints its canonical trace.
func (a *flowgraphTraceArgs) Run(c *cli.Context) error {
	// Trace either a specific node on one graph or all authorized uses of an object.
	var traces []*flowgraph.FlowgraphNodeTrace
	if a.nodeID != "" {
		svc, key, cleanup, err := a.mountResource(c)
		if err != nil {
			return err
		}
		defer cleanup()
		resp, err := svc.GetFlowgraph(c.Context, &flowgraph.GetFlowgraphRequest{})
		if err != nil {
			return errors.Wrap(err, "read flowgraph")
		}
		tr, ok := flowgraph.TraceFlowgraphNode(key, resp.GetSnapshot(), a.nodeID, flowgraph.TraceOptions{
			CanEdit:     true,
			CanReadLogs: true,
		})
		if !ok {
			return errors.Errorf("node %q not found in %s", a.nodeID, key)
		}
		traces = []*flowgraph.FlowgraphNodeTrace{tr}
	} else {
		if c.NArg() != 1 {
			return errors.New("trace requires <object-key> or --node <node-id>")
		}
		engine, cleanup, err := a.mountEngine(c)
		if err != nil {
			return err
		}
		defer cleanup()
		err = world.ExecTransaction(c.Context, engine, false, func(ctx context.Context, tx world.WorldState) error {
			var terr error
			traces, terr = flowgraph.TraceObject(ctx, tx, c.Args().First(), flowgraph.TraceOptions{
				CanEdit:     !tx.GetReadOnly(),
				CanReadLogs: true,
			})
			return terr
		})
		if err != nil {
			return err
		}
	}

	// Emit JSON/YAML when requested, or a structured text summary.
	if a.output == "json" || a.output == "yaml" {
		return formatOutput([]byte(marshalTracesJSON(traces)), a.output)
	}
	return writeTracesText(os.Stdout, traces)
}

// writeTracesText renders canonical node traces in plain CLI text.
func writeTracesText(w io.Writer, traces []*flowgraph.FlowgraphNodeTrace) error {
	// Report empty results without leaking restricted matches.
	if len(traces) == 0 {
		_, err := io.WriteString(w, "No authorized Flowgraph matches found.\n")
		return err
	}

	// Print each authorized trace with identity, missing link, evidence, and actions.
	for i, tr := range traces {
		if i > 0 {
			_, _ = io.WriteString(w, "\n")
		}
		writeFields(w, [][2]string{
			{"Object", tr.ObjectKey},
			{"Flowgraph", tr.FlowgraphKey},
			{"Node", tr.NodeID},
			{"Type", tr.NodeType},
			{"Revision", strconv.FormatUint(tr.Revision, 10)},
			{"State", tr.State},
			{"Owner", tr.Ownership.Owner + " (edit via " + tr.Ownership.EditableVia + ")"},
		})
		if tr.FirstMissingLink != nil {
			writeFields(w, [][2]string{
				{"First missing link", tr.FirstMissingLink.Stage + " @ " + tr.FirstMissingLink.Source + ": " + tr.FirstMissingLink.Detail},
			})
		}
		if len(tr.UnmetRequirements) > 0 {
			writeFields(w, [][2]string{{"Unmet requirements", strings.Join(tr.UnmetRequirements, "; ")}})
		}
		if len(tr.Evidence) > 0 {
			writeFields(w, [][2]string{{"Evidence", strings.Join(tr.Evidence, "; ")}})
		}
		rows := [][]string{{"ACTION", "STATUS", "REASON"}}
		for _, act := range tr.Actions {
			status := "allowed"
			if !act.Allowed {
				status = "denied (" + strconv.Itoa(act.DeniedCode) + ")"
			}
			rows = append(rows, []string{act.Action, status, act.DeniedReason})
		}
		_, _ = io.WriteString(w, "\nACTIONS:\n")
		writeTable(w, "  ", rows)
	}
	return nil
}

// buildFlowgraphHelpCommand builds the help subcommand that opens operation
// Help directly for a Flowgraph node.
func buildFlowgraphHelpCommand() *cli.Command {
	args := &flowgraphArgs{}
	return &cli.Command{
		Name:      "help-node",
		Usage:     "show contextual operation Help for a node in a Flowgraph",
		ArgsUsage: "<node-id>",
		Flags:     args.BuildFlags(),
		Action: func(c *cli.Context) error {
			// Read the graph snapshot and resolve the named node's operation Help.
			if c.NArg() != 1 {
				return errors.New("help-node requires <node-id>")
			}
			svc, key, cleanup, err := args.mountResource(c)
			if err != nil {
				return err
			}
			defer cleanup()
			resp, err := svc.GetFlowgraph(c.Context, &flowgraph.GetFlowgraphRequest{})
			if err != nil {
				return errors.Wrap(err, "read flowgraph")
			}
			node := resp.GetSnapshot().GetState().GetNodes()[c.Args().First()]
			if node == nil {
				return errors.Errorf("node %q not found in %s", c.Args().First(), key)
			}

			// Format the operation Help as JSON, YAML, or plain text.
			help := flowgraph.ResolveOperationHelp(node)
			if args.output == "json" || args.output == "yaml" {
				return formatOutput([]byte(marshalOperationHelpJSON(help)), args.output)
			}
			writeFields(os.Stdout, [][2]string{
				{"Operation", help.OperationID},
				{"Title", help.Title},
				{"Summary", help.Summary},
				{"Example", help.Example},
				{"Docs", help.DocPath},
			})
			if len(help.Troubleshooting) > 0 {
				_, _ = io.WriteString(os.Stdout, "\nTROUBLESHOOTING:\n")
				for _, hint := range help.Troubleshooting {
					_, _ = io.WriteString(os.Stdout, "  - "+hint+"\n")
				}
			}
			return nil
		},
	}
}

// marshalTracesJSON encodes FlowgraphNodeTrace values as deterministic JSON without reflection.
func marshalTracesJSON(traces []*flowgraph.FlowgraphNodeTrace) string {
	// Encode each trace object in deterministic key order.
	var b strings.Builder
	b.WriteByte('[')
	for i, tr := range traces {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"objectKey":` + quoteJSONString(tr.ObjectKey))
		b.WriteString(`,"flowgraphKey":` + quoteJSONString(tr.FlowgraphKey))
		b.WriteString(`,"nodeId":` + quoteJSONString(tr.NodeID))
		b.WriteString(`,"nodeType":` + quoteJSONString(tr.NodeType))
		b.WriteString(`,"revision":` + strconv.FormatUint(tr.Revision, 10))
		b.WriteString(`,"state":` + quoteJSONString(tr.State))
		b.WriteString(`,"owner":` + quoteJSONString(tr.Ownership.Owner))
		b.WriteString(`,"editableVia":` + quoteJSONString(tr.Ownership.EditableVia))
		if tr.FirstMissingLink != nil {
			b.WriteString(`,"firstMissingLink":{"stage":` + quoteJSONString(tr.FirstMissingLink.Stage) +
				`,"source":` + quoteJSONString(tr.FirstMissingLink.Source) +
				`,"detail":` + quoteJSONString(tr.FirstMissingLink.Detail) + `}`)
		}
		b.WriteString(`,"unmetRequirements":` + marshalStringListJSON(tr.UnmetRequirements))
		b.WriteString(`,"evidence":` + marshalStringListJSON(tr.Evidence))
		b.WriteString(`,"actions":[`)
		for j, act := range tr.Actions {
			if j > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"action":` + quoteJSONString(act.Action) +
				`,"allowed":` + strconv.FormatBool(act.Allowed) +
				`,"deniedCode":` + strconv.Itoa(act.DeniedCode) +
				`,"deniedReason":` + quoteJSONString(act.DeniedReason) + `}`)
		}
		b.WriteString(`]}`)
	}
	b.WriteByte(']')
	return b.String()
}

// marshalOperationHelpJSON encodes OperationHelp as JSON without reflection.
func marshalOperationHelpJSON(help flowgraph.OperationHelp) string {
	return `{"operationId":` + quoteJSONString(help.OperationID) +
		`,"title":` + quoteJSONString(help.Title) +
		`,"summary":` + quoteJSONString(help.Summary) +
		`,"example":` + quoteJSONString(help.Example) +
		`,"docPath":` + quoteJSONString(help.DocPath) +
		`,"troubleshooting":` + marshalStringListJSON(help.Troubleshooting) + `}`
}

// marshalStringListJSON encodes a slice of strings as a JSON array.
func marshalStringListJSON(items []string) string {
	// Quote and join each string element into a JSON array.
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range items {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(quoteJSONString(s))
	}
	b.WriteByte(']')
	return b.String()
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
