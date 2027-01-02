package trace

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// TestWriteTreeZeroDurationAndNoMutation verifies WriteTree does not emit
// NaN/+Inf percentages when a parent has zero duration and does not mutate the
// caller's TaskNode tree in place.
func TestWriteTreeZeroDurationAndNoMutation(t *testing.T) {
	child := &TaskNode{
		Name:     "root/child",
		Duration: 5 * time.Millisecond,
	}
	root := &TaskNode{
		Name:     "root",
		Duration: 0,
		Children: []*TaskNode{child},
	}

	var buf bytes.Buffer
	WriteTree(&buf, root)
	out := buf.String()
	if strings.Contains(out, "NaN") || strings.Contains(out, "Inf") {
		t.Fatalf("WriteTree emitted invalid percentage:\n%s", out)
	}
	if child.Name != "root/child" {
		t.Fatalf("WriteTree mutated child.Name to %q", child.Name)
	}
	if child.ParentPct != 0 {
		t.Fatalf("WriteTree mutated child.ParentPct to %v", child.ParentPct)
	}
}
