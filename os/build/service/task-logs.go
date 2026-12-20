package os_build_service

import (
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_task "github.com/s4wave/spacewave/forge/task"
	os_build "github.com/s4wave/spacewave/os/build"
)

const (
	// maxLogLinesPerFrame bounds each WatchBuildTaskLogsResponse frame so large
	// log histories stream incrementally without oversized RPC messages.
	maxLogLinesPerFrame = 256
	// sandboxTruncatedMarker matches the notice emitted when live streaming caps.
	sandboxTruncatedMarker = "live output capped at 512 KiB"
)

// WatchBuildTaskLogs streams bounded incremental log lines for one Forge Task
// in a run's isolated child Space using World WaitSeqno (zero polling),
// supporting offset-based resume via after_seq and optional final .log tail.
func (s *Service) WatchBuildTaskLogs(
	req *WatchBuildTaskLogsRequest,
	strm SRPCOSBuildService_WatchBuildTaskLogsStream,
) error {
	// Enforce Space caller authorization and validate required request fields.
	ctx := strm.Context()
	if err := s.requireCaller(ctx); err != nil {
		return err
	}
	if req == nil || strings.TrimSpace(req.GetRunId()) == "" {
		return errors.Wrap(ErrRunNotFound, "run_id is required")
	}
	taskName := strings.TrimSpace(req.GetTaskName())
	if taskName == "" {
		return errors.Wrap(os_build.ErrInvalidSpec, "task_name is required")
	}

	// Open the run's isolated child Space and locate the requested step in its Plan.
	childWS, plan, _, release, err := s.resolveChildWorldAndPlan(ctx, req.GetRunId(), req.GetChildSpaceId())
	if err != nil {
		return err
	}
	defer release()
	step, ok := plan.Steps[taskName]
	if !ok || step == nil {
		return errors.Wrapf(ErrRunNotFound, "task %q not found in run %q", taskName, req.GetRunId())
	}

	// Stream new log lines strictly after after_seq on each child World revision.
	lastSeq := req.GetAfterSeq()
	sentInitial := false
	for {
		seqno, err := childWS.GetSeqno(ctx)
		if err != nil {
			return err
		}
		state, err := readTaskLogState(ctx, childWS, step, req.GetIncludeFinalTail())
		if err != nil {
			return err
		}
		var delta []*BuildLogLine
		if lastSeq < uint64(len(state.lines)) {
			delta = state.lines[lastSeq:]
		}
		if len(delta) > 0 || !sentInitial || state.complete {
			if err := sendTaskLogFrames(strm, taskName, state, delta, &lastSeq); err != nil {
				return err
			}
			sentInitial = true
		}
		if !req.GetFollow() || state.complete {
			return nil
		}
		if _, err := childWS.WaitSeqno(ctx, seqno+1); err != nil {
			return err
		}
	}
}

// taskLogState holds the current Task execution state and full sequenced lines.
type taskLogState struct {
	taskState string
	complete  bool
	failed    bool
	canceled  bool
	truncated bool
	lines     []*BuildLogLine
}

// readTaskLogState inspects one Forge Task in childWS and builds its monotonic
// 1-based BuildLogLine sequence, optionally appending the final .log tail.
func readTaskLogState(
	ctx context.Context,
	childWS world.WorldState,
	step *os_build.StepPlan,
	includeFinalTail bool,
) (*taskLogState, error) {
	// Look up the Forge Task in childWS; a not-yet-submitted task is pending.
	task, taskObj, err := forge_task.LookupTask(ctx, childWS, step.TaskKey)
	world.ReleaseObjectState(taskObj)
	if err != nil {
		return &taskLogState{taskState: "PENDING"}, nil
	}
	if task == nil {
		return &taskLogState{taskState: "PENDING"}, nil
	}

	// Collect Execution.LogEntries across sorted Passes and Executions.
	passKeys, err := forge_task.ListTaskPasses(ctx, childWS, step.TaskKey)
	if err != nil {
		return nil, errors.Wrapf(err, "list task passes %q", step.TaskKey)
	}
	slices.Sort(passKeys)
	out := &taskLogState{
		taskState: task.GetTaskState().String(),
		complete:  task.IsComplete(),
		failed:    task.GetResult().GetFailError() != "" && !task.GetResult().GetCanceled(),
		canceled:  task.GetResult().GetCanceled(),
	}
	diagRefs := make(map[string]*block.BlockRef)
	for _, v := range task.GetValueSet().GetOutputs() {
		if bktRef, berr := v.ToBucketRef(); berr == nil && bktRef != nil && !bktRef.GetRootRef().GetEmpty() {
			diagRefs[v.GetName()] = bktRef.GetRootRef()
		}
	}
	var seq uint64
	for _, passKey := range passKeys {
		execKeys, perr := forge_pass.ListPassExecutions(ctx, childWS, passKey)
		if perr != nil {
			continue
		}
		slices.Sort(execKeys)
		for _, execKey := range execKeys {
			execBody, execObj, eerr := forge_execution.LookupExecution(ctx, childWS, execKey)
			world.ReleaseObjectState(execObj)
			if eerr != nil || execBody == nil {
				continue
			}
			for _, entry := range execBody.GetLogEntries() {
				level := entry.GetLevel()
				if level == "" {
					level = "info"
				}
				ts := entry.GetTimestamp()
				rawLines := strings.Split(strings.TrimRight(entry.GetMessage(), "\n"), "\n")
				for _, line := range rawLines {
					seq++
					if strings.Contains(line, sandboxTruncatedMarker) {
						out.truncated = true
					}
					out.lines = append(out.lines, &BuildLogLine{
						Seq:       seq,
						Level:     level,
						Text:      line,
						Timestamp: ts,
					})
				}
			}
			for _, v := range execBody.GetValueSet().GetOutputs() {
				if _, exists := diagRefs[v.GetName()]; exists {
					continue
				}
				if bktRef, berr := v.ToBucketRef(); berr == nil && bktRef != nil && !bktRef.GetRootRef().GetEmpty() {
					diagRefs[v.GetName()] = bktRef.GetRootRef()
				}
			}
		}
	}

	// On completion, append the published .log artifact tail when live entries
	// were empty or capped so the caller always receives the authoritative final tail.
	if out.complete && includeFinalTail && (len(out.lines) == 0 || out.truncated) {
		tailLines := readDeclaredLogTailLines(ctx, childWS, step.OutputFiles, diagRefs)
		for _, line := range tailLines {
			seq++
			out.lines = append(out.lines, &BuildLogLine{
				Seq:           seq,
				Level:         "info",
				Text:          line,
				FromFinalTail: true,
			})
		}
	}
	return out, nil
}

// readDeclaredLogTailLines reads the first present .log output file and splits
// its bounded tail into individual lines.
func readDeclaredLogTailLines(
	ctx context.Context,
	childWS world.WorldState,
	outputFiles []string,
	outRefs map[string]*block.BlockRef,
) []string {
	for _, name := range outputFiles {
		if !strings.HasSuffix(name, ".log") {
			continue
		}
		ref := outRefs[name]
		if ref == nil || ref.GetEmpty() {
			continue
		}
		raw, err := os_build.ReadBlockOutput(ctx, childWS, ref)
		if err != nil || len(raw) == 0 {
			continue
		}
		trimmed := strings.TrimRight(string(raw), "\n")
		if trimmed == "" {
			return nil
		}
		return strings.Split(trimmed, "\n")
	}
	return nil
}

// sendTaskLogFrames splits delta into bounded maxLogLinesPerFrame responses,
// advancing lastSeq monotonically.
func sendTaskLogFrames(
	strm SRPCOSBuildService_WatchBuildTaskLogsStream,
	taskName string,
	state *taskLogState,
	delta []*BuildLogLine,
	lastSeq *uint64,
) error {
	// Always emit at least one status frame even when delta is empty.
	if len(delta) == 0 {
		return strm.Send(&WatchBuildTaskLogsResponse{
			TaskName:  taskName,
			TaskState: state.taskState,
			Complete:  state.complete,
			Failed:    state.failed,
			Canceled:  state.canceled,
			NextSeq:   *lastSeq,
			Truncated: state.truncated,
		})
	}
	for start := 0; start < len(delta); start += maxLogLinesPerFrame {
		end := min(start+maxLogLinesPerFrame, len(delta))
		chunk := delta[start:end]
		*lastSeq = chunk[len(chunk)-1].GetSeq()
		if err := strm.Send(&WatchBuildTaskLogsResponse{
			TaskName:  taskName,
			TaskState: state.taskState,
			Complete:  state.complete && end == len(delta),
			Failed:    state.failed && end == len(delta),
			Canceled:  state.canceled && end == len(delta),
			Lines:     chunk,
			NextSeq:   *lastSeq,
			Truncated: state.truncated,
		}); err != nil {
			return err
		}
	}
	return nil
}
