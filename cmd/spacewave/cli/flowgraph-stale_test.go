//go:build !js

package spacewave_cli

import (
	"strings"
	"testing"

	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestWriteEditedNodes shows the current body of each node a refused edit named,
// once and in order, and says which of them is gone.
func TestWriteEditedNodes(t *testing.T) {
	// Name one node twice, one that is gone, and leave one out.
	request := &flowgraph.UpdateFlowgraphRequest{
		SetNodes:      map[string]*flowgraph.FlowgraphNode{"tcp": {TypeId: "tcp-port"}, "gone": {TypeId: "tcp-port"}},
		SetPlacements: map[string]*flowgraph.FlowgraphPlacements{"tcp": {}},
	}
	state := &flowgraph.Flowgraph{Nodes: map[string]*flowgraph.FlowgraphNode{
		"tcp":   {TypeId: "tcp-port", Parameters: map[string]string{"address": "127.0.0.1:1"}},
		"other": {TypeId: "tcp-port"},
	}}

	// Require the current settings, not the refused ones.
	var out strings.Builder
	if err := writeEditedNodes(&out, request, state); err != nil {
		t.Fatal(err)
	}
	want := "\nCurrent node gone: removed\n" +
		"\nCurrent node tcp: " + `{"typeId":"tcp-port","parameters":{"address":"127.0.0.1:1"}}` + "\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}
