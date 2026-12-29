//go:build !js

package flowgraph_run

import (
	"strings"
	"testing"

	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestNestedCompositeFailurePreservesFullCausalPath verifies that a two-level
// nested composite failure preserves every ancestor Step, child Flowgraph key,
// and failing leaf Step in the root pause reason.
func TestNestedCompositeFailurePreservesFullCausalPath(t *testing.T) {
	// Format a leaf failure inside flowgraph/inner, then propagate through flowgraph/mid to root.
	innerRun := &s4wave_flowgraph.FlowgraphRun{
		FlowgraphKey: "flowgraph/inner",
		PausedNode:   "leaf",
		PauseReason:  "exit status 2: schema mismatch",
	}
	midReason := formatCompositeFailure("inner-call", "flowgraph/inner", innerRun, "paused")
	if !strings.Contains(midReason, "inner-call -> flowgraph/inner/leaf: exit status 2: schema mismatch") {
		t.Fatalf("mid causal path = %q", midReason)
	}

	midRun := &s4wave_flowgraph.FlowgraphRun{
		FlowgraphKey: "flowgraph/mid",
		PausedNode:   "inner-call",
		PauseReason:  midReason,
	}
	rootReason := formatCompositeFailure("stage", "flowgraph/mid", midRun, "paused")
	want := "composite run paused at stage -> flowgraph/mid/inner-call -> flowgraph/inner/leaf: exit status 2: schema mismatch"
	if rootReason != want {
		t.Fatalf("root causal path = %q, want %q", rootReason, want)
	}
}
