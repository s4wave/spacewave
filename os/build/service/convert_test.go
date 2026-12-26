package os_build_service

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	os_build "github.com/s4wave/spacewave/os/build"
)

func TestRunSnapshotToProtoBoundsTaskLogs(t *testing.T) {
	const taskCount = 250
	const linesPerTask = 500
	plan := &os_build.Plan{
		RunID:        "run-large-graph",
		WorkspaceKey: "os/workspace/test",
		Mode:         os_build.BuildModeGraph,
		Order:        make([]string, 0, taskCount),
		Steps:        make(map[string]*os_build.StepPlan, taskCount),
	}
	snap := &os_build.RunSnapshot{
		RunID: "run-large-graph",
		Phase: os_build.PhaseFailed,
		Tasks: make(map[string]*os_build.TaskSnapshot, taskCount),
	}

	// Populate 250 tasks with ~25 MB of raw compiler logs plus one oversized line.
	longLine := "gcc " + strings.Repeat("-I/opt/include ", 80)
	for i := range taskCount {
		name := fmt.Sprintf("pkg-task-%03d", i)
		plan.Order = append(plan.Order, name)
		plan.Steps[name] = &os_build.StepPlan{Name: name, Kind: os_build.StepKindPackage}
		logs := make([]string, 0, linesPerTask)
		for j := range linesPerTask - 1 {
			logs = append(logs, fmt.Sprintf("line-%04d: compiling object %s/%d.o", j, name, j))
		}
		logs = append(logs, longLine)
		snap.Tasks[name] = &os_build.TaskSnapshot{
			Name:     name,
			TaskKey:  "forge/job/test/task/" + name,
			State:    "COMPLETE",
			Complete: i != taskCount-1,
			Failed:   i == taskCount-1,
			Logs:     logs,
		}
	}

	protoSnap := runSnapshotToProto(plan, snap, "devices/test", "worker/test", "cluster/test", nil, nil, time.Now().UTC())
	wire, err := protoSnap.MarshalVT()
	if err != nil {
		t.Fatalf("MarshalVT: %v", err)
	}
	const maxAllowedWireBytes = 2 * 1024 * 1024
	if len(wire) >= maxAllowedWireBytes {
		t.Fatalf("BuildRunSnapshot wire size = %d bytes, want < %d bytes", len(wire), maxAllowedWireBytes)
	}

	// Confirm the most recent tail lines are retained in order and oversized lines are truncated.
	lastTask := protoSnap.GetTasks()[taskCount-1]
	gotLogs := lastTask.GetLogs()
	if len(gotLogs) == 0 || len(gotLogs) > maxSnapshotTaskLogLines {
		t.Fatalf("last task logs count = %d, want in [1, %d]", len(gotLogs), maxSnapshotTaskLogLines)
	}
	lastLine := gotLogs[len(gotLogs)-1]
	if len(lastLine) > maxSnapshotTaskLogLineBytes || !strings.HasSuffix(lastLine, "...") {
		t.Fatalf("expected truncated final line <= %d bytes with ellipsis, got len=%d", maxSnapshotTaskLogLineBytes, len(lastLine))
	}
	if len(protoSnap.GetFailed().GetLogTail()) == 0 {
		t.Fatal("expected failed outcome LogTail to remain populated")
	}
}

// TestBoundSnapshotTaskLogsSplitsNewlinesAndKeepsWholeTrailingLines verifies
// newline splitting, whole-line byte budgeting, and single-line truncation.
func TestBoundSnapshotTaskLogsSplitsNewlinesAndKeepsWholeTrailingLines(t *testing.T) {
	// Multi-line entries split on newlines and preserve chronological order.
	got := boundSnapshotTaskLogs([]string{"alpha\nbeta\n", "gamma\r\ndelta"})
	want := []string{"alpha", "beta", "gamma", "delta"}
	if !slices.Equal(got, want) {
		t.Fatalf("multi-line split = %q, want %q", got, want)
	}

	// Whole lines within maxSnapshotTaskLogLineBytes are kept whole up to maxSnapshotTaskLogBytes.
	line300 := strings.Repeat("a", 300)
	var chunk strings.Builder
	for i := range 20 {
		fmt.Fprintf(&chunk, "row-%02d-%s\n", i, line300)
	}
	bounded := boundSnapshotTaskLogs([]string{chunk.String()})
	if len(bounded) == 0 || len(bounded) >= 20 {
		t.Fatalf("byte-bounded whole-line count = %d, want in [1, 19]", len(bounded))
	}
	total := 0
	for _, line := range bounded {
		if strings.HasSuffix(line, "...") {
			t.Fatalf("expected whole line without truncation, got %q", line)
		}
		total += len(line)
	}
	if total > maxSnapshotTaskLogBytes {
		t.Fatalf("total bytes = %d, want <= %d", total, maxSnapshotTaskLogBytes)
	}
	if !strings.HasPrefix(bounded[len(bounded)-1], "row-19-") {
		t.Fatalf("expected newest trailing line row-19, got %q", bounded[len(bounded)-1])
	}

	// Only a single line exceeding maxSnapshotTaskLogLineBytes is truncated.
	oversized := strings.Repeat("x", maxSnapshotTaskLogLineBytes+100)
	trunc := boundSnapshotTaskLogs([]string{"ok\n" + oversized})
	if len(trunc) != 2 || trunc[0] != "ok" {
		t.Fatalf("oversized split = %q", trunc)
	}
	if len(trunc[1]) != maxSnapshotTaskLogLineBytes || !strings.HasSuffix(trunc[1], "...") {
		t.Fatalf("oversized line len=%d suffix=%q, want len=%d with ...", len(trunc[1]), trunc[1][len(trunc[1])-3:], maxSnapshotTaskLogLineBytes)
	}
}
