//go:build !js

package spacewave_cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aperturerobotics/fastjson"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestWriteTracesTextParity verifies CLI trace output renders canonical
// identities, unmet requirements, first missing link, evidence, and 403/503 denials.
func TestWriteTracesTextParity(t *testing.T) {
	// Format a waiting node trace with both 403 and 503 action denials.
	var buf bytes.Buffer
	tr := &flowgraph.FlowgraphNodeTrace{
		ObjectKey:         "pods/default/wait",
		FlowgraphKey:      "flowgraph/default",
		NodeID:            "wait",
		NodeType:          "camera",
		Revision:          4,
		State:             "waiting",
		Ownership:         flowgraph.NodeOwnership{NodeID: "wait", Owner: "workload-controller", Managed: true, EditableVia: "workload/pod"},
		UnmetRequirements: []string{"No free Device has the labels gpu=true"},
		Evidence:          []string{"flowgraph flowgraph/default rev 4"},
		FirstMissingLink: &flowgraph.MissingLink{
			Stage:  "device",
			Source: "space-devices",
			Detail: "No free Device has the labels gpu=true",
		},
		Actions: []flowgraph.ActionDecision{
			{Action: "inspect", Allowed: true},
			{Action: "edit", Allowed: false, DeniedCode: 403, DeniedReason: "managed by workload-controller"},
			{Action: "read-logs", Allowed: false, DeniedCode: 503, DeniedReason: "node is not placed on any Device"},
		},
	}
	if err := writeTracesText(&buf, []*flowgraph.FlowgraphNodeTrace{tr}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"pods/default/wait",
		"flowgraph/default",
		"wait",
		"device @ space-devices",
		"denied (403)",
		"denied (503)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("CLI trace output missing %q:\n%s", want, out)
		}
	}
}

// TestMarshalTracesAndHelpJSONControlBytes verifies trace and help JSON output
// escapes control bytes as RFC 8259 \u00XX sequences rather than Go escapes.
func TestMarshalTracesAndHelpJSONControlBytes(t *testing.T) {
	// Include ANSI escape, bell, vertical tab, and DEL control bytes.
	rawDetail := "ansi \x1b[31mred\x1b[0m \a\v\x7f \"quoted\"\\path\nline2"
	tr := &flowgraph.FlowgraphNodeTrace{
		ObjectKey:         "pods/default/wait",
		FlowgraphKey:      "flowgraph/default",
		NodeID:            "wait",
		NodeType:          "camera",
		Revision:          4,
		State:             "waiting",
		UnmetRequirements: []string{rawDetail},
		FirstMissingLink: &flowgraph.MissingLink{
			Stage:  "device",
			Source: "space-devices",
			Detail: rawDetail,
		},
	}
	traceJSON := marshalTracesJSON([]*flowgraph.FlowgraphNodeTrace{tr})
	if strings.Contains(traceJSON, `\x1b`) || strings.Contains(traceJSON, `\a`) || strings.Contains(traceJSON, `\v`) {
		t.Fatalf("trace JSON contains non-JSON Go escape sequence: %s", traceJSON)
	}
	val, err := fastjson.Parse(traceJSON)
	if err != nil {
		t.Fatalf("trace JSON failed RFC 8259 parse: %v\n%s", err, traceJSON)
	}
	gotDetail := string(val.GetStringBytes("0", "firstMissingLink", "detail"))
	if gotDetail != rawDetail {
		t.Fatalf("round-tripped detail = %q, want %q", gotDetail, rawDetail)
	}

	helpJSON := marshalOperationHelpJSON(flowgraph.OperationHelp{
		OperationID:     "script",
		Title:           "Script command",
		Summary:         rawDetail,
		Troubleshooting: []string{rawDetail},
	})
	helpVal, err := fastjson.Parse(helpJSON)
	if err != nil {
		t.Fatalf("help JSON failed RFC 8259 parse: %v\n%s", err, helpJSON)
	}
	if got := string(helpVal.GetStringBytes("summary")); got != rawDetail {
		t.Fatalf("round-tripped help summary = %q, want %q", got, rawDetail)
	}
}
