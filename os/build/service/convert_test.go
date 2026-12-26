package os_build_service

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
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

// TestRunSnapshotToProtoDerivesDurableUpdatedAt verifies that runSnapshotToProto
// derives UpdatedAt from durable run/task timestamps (falling back to run start
// and plan creation time) instead of read-time time.Now().
func TestRunSnapshotToProtoDerivesDurableUpdatedAt(t *testing.T) {
	// Build a plan and snapshot carrying durable job and task event timestamps.
	planCreated := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	runStarted := planCreated.Add(5 * time.Second)
	taskStarted := planCreated.Add(10 * time.Second)
	taskLastLog := planCreated.Add(42 * time.Second)
	taskFinished := planCreated.Add(30 * time.Second)
	readNowA := planCreated.Add(2 * time.Hour)
	readNowB := planCreated.Add(5 * time.Hour)
	plan := &os_build.Plan{
		RunID:     "run-durable-ts",
		CreatedAt: planCreated,
		Order:     []string{"compile"},
	}
	snap := &os_build.RunSnapshot{
		RunID:     "run-durable-ts",
		Phase:     os_build.PhaseRunning,
		StartedAt: runStarted,
		Tasks: map[string]*os_build.TaskSnapshot{
			"compile": {
				Name:       "compile",
				StartedAt:  taskStarted,
				FinishedAt: taskFinished,
				LastLogAt:  taskLastLog,
			},
		},
	}

	// Verify repeated projections with different read-time clocks return the
	// exact same latest durable task timestamp (taskLastLog).
	protoA := runSnapshotToProto(plan, snap, "dev/1", "worker/1", "cluster/1", nil, nil, readNowA)
	protoB := runSnapshotToProto(plan, snap, "dev/1", "worker/1", "cluster/1", nil, nil, readNowB)
	if got := protoA.GetUpdatedAt().AsTime(); !got.Equal(taskLastLog) {
		t.Fatalf("UpdatedAt=%v, want durable taskLastLog=%v", got, taskLastLog)
	}
	if got := protoB.GetUpdatedAt().AsTime(); !got.Equal(taskLastLog) {
		t.Fatalf("repeated projection UpdatedAt=%v, want stable %v", got, taskLastLog)
	}

	// Verify fallback to snap.StartedAt when tasks carry no durable timestamps.
	noTaskTsSnap := &os_build.RunSnapshot{
		RunID:     "run-durable-ts",
		Phase:     os_build.PhaseRunning,
		StartedAt: runStarted,
		Tasks: map[string]*os_build.TaskSnapshot{
			"compile": {Name: "compile"},
		},
	}
	protoStart := runSnapshotToProto(plan, noTaskTsSnap, "dev/1", "worker/1", "cluster/1", nil, nil, readNowA)
	if got := protoStart.GetUpdatedAt().AsTime(); !got.Equal(runStarted) {
		t.Fatalf("UpdatedAt without task timestamps=%v, want snap.StartedAt=%v", got, runStarted)
	}

	// Verify fallback to plan.CreatedAt when snap has no timestamps, and finally
	// to the caller fallback when neither snap nor plan has a durable timestamp.
	emptySnap := &os_build.RunSnapshot{RunID: "run-durable-ts", Phase: os_build.PhasePlanned}
	protoPlan := runSnapshotToProto(plan, emptySnap, "dev/1", "worker/1", "cluster/1", nil, nil, readNowA)
	if got := protoPlan.GetUpdatedAt().AsTime(); !got.Equal(planCreated) {
		t.Fatalf("UpdatedAt without snap timestamps=%v, want plan.CreatedAt=%v", got, planCreated)
	}
	protoFallback := runSnapshotToProto(&os_build.Plan{RunID: "run-durable-ts"}, emptySnap, "dev/1", "worker/1", "cluster/1", nil, nil, readNowB)
	if got := protoFallback.GetUpdatedAt().AsTime(); !got.Equal(readNowB) {
		t.Fatalf("UpdatedAt without any durable timestamp=%v, want fallback=%v", got, readNowB)
	}
}

// TestBoundSnapshotTaskLogsTruncatesOnRuneBoundary verifies that cutting an
// oversized line of multibyte text never splits a rune.
func TestBoundSnapshotTaskLogsTruncatesOnRuneBoundary(t *testing.T) {
	// Shift each rune width across the limit so every split position occurs.
	for _, r := range []string{"\u00e9", "\u20ac", "\U0001f600"} {
		for pad := range len(r) {
			line := strings.Repeat("x", pad) + strings.Repeat(r, maxSnapshotTaskLogLineBytes)
			got := boundSnapshotTaskLogs([]string{line})
			if len(got) != 1 {
				t.Fatalf("rune %q pad %d: got %d lines, want 1", r, pad, len(got))
			}

			// Require valid text that drops less than one rune below the limit.
			kept, marked := strings.CutSuffix(got[0], "...")
			if !marked || !utf8.ValidString(got[0]) || !strings.HasPrefix(line, kept) {
				t.Fatalf("rune %q pad %d: truncated line = %q", r, pad, got[0])
			}
			if n := len(got[0]); n > maxSnapshotTaskLogLineBytes || n <= maxSnapshotTaskLogLineBytes-len(r) {
				t.Fatalf("rune %q pad %d: truncated to %d bytes", r, pad, n)
			}
		}
	}
}

// TestDeriveSnapshotUpdatedAtTransitionAndUnsetTimes verifies that a recorded
// service transition is newer than older task events, and that empty protobuf
// timestamps never count as events.
func TestDeriveSnapshotUpdatedAtTransitionAndUnsetTimes(t *testing.T) {
	// Require the transition time over older task logs for each service transition.
	lastLog := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	transition := lastLog.Add(40 * time.Minute)
	tasks := map[string]*os_build.TaskSnapshot{"compile": {Name: "compile", StartedAt: lastLog.Add(-time.Minute), LastLogAt: lastLog}}
	for _, phase := range []os_build.RunPhase{os_build.PhaseCanceled, os_build.PhaseFailed, os_build.PhaseWorkerLost} {
		snap := &os_build.RunSnapshot{Phase: phase, Tasks: tasks, TransitionedAt: transition}
		if got := deriveSnapshotUpdatedAt(nil, snap, transition.Add(time.Hour)); !got.Equal(transition) {
			t.Fatalf("%s UpdatedAt = %v, want transition %v", phase, got, transition)
		}
	}

	// Require nil and empty timestamps to read as unset.
	var missing *timestamp.Timestamp
	unset := (&timestamp.Timestamp{}).AsTime()
	if got := os_build.LatestTime(missing.AsTime(), unset, time.Time{}); !got.IsZero() {
		t.Fatalf("LatestTime of unset timestamps = %v, want zero", got)
	}

	// Require epoch values on the snapshot and plan to reach the fallback.
	plan := &os_build.Plan{CreatedAt: unset}
	snap := &os_build.RunSnapshot{
		StartedAt: unset, UpdatedAt: unset, FinishedAt: unset, TransitionedAt: unset,
		Tasks: map[string]*os_build.TaskSnapshot{"compile": {StartedAt: unset, LastLogAt: unset}},
	}
	if got := deriveSnapshotUpdatedAt(plan, snap, transition); !got.Equal(transition) {
		t.Fatalf("UpdatedAt from epoch timestamps = %v, want fallback %v", got, transition)
	}
}
