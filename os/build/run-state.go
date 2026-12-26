package os_build

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_task "github.com/s4wave/spacewave/forge/task"
)

// RunPhase records the authoritative lifecycle state of one OS build run,
// matching the BuildRun.tla formal model.
type RunPhase string

const (
	// PhasePlanned means the plan is frozen and has not been submitted.
	PhasePlanned RunPhase = "planned"
	// PhaseRunning means the Forge Job is live in the child Space.
	PhaseRunning RunPhase = "running"
	// PhaseVerifying means the Forge Job completed and output trees are being read back.
	PhaseVerifying RunPhase = "verifying"
	// PhaseSucceeded means the Forge Job succeeded AND every required output tree
	// has been read back and verified.
	PhaseSucceeded RunPhase = "succeeded"
	// PhaseFailed means compilation, assembly, or output verification failed.
	PhaseFailed RunPhase = "failed"
	// PhaseCanceled means cancellation drained the Forge Job without publishing outputs.
	PhaseCanceled RunPhase = "canceled"
	// PhaseAccessDenied means missing child Space grants or Worker sandbox consent
	// blocked execution with zero host fallback.
	PhaseAccessDenied RunPhase = "access_denied"
	// PhaseWorkerLost means the assigned Worker disappeared before completion.
	PhaseWorkerLost RunPhase = "worker_lost"
	// PhaseStale means the workspace changed after planning and requires a fresh plan.
	PhaseStale RunPhase = "stale"
)

// IsTerminal reports whether p is a terminal build run phase.
func (p RunPhase) IsTerminal() bool {
	switch p {
	case PhaseSucceeded, PhaseFailed, PhaseCanceled, PhaseAccessDenied, PhaseWorkerLost, PhaseStale:
		return true
	default:
		return false
	}
}

// MaxLogTailBytes bounds the diagnostic log tail exposed on TaskSnapshot and
// RunSnapshot so failed command output stays bounded across UI and RPC layers.
const MaxLogTailBytes = 4096

// logTailTruncatedPrefix marks a LogTail truncated to MaxLogTailBytes.
const logTailTruncatedPrefix = "...(truncated)\n"

// RunSnapshot is the reconnectable, ledger-derived state of one build run.
type RunSnapshot struct {
	// RunID is the run identifier from the frozen Plan.
	RunID string
	// JobKey is the Forge Job object key in the child Space.
	JobKey string
	// ChildSpaceID identifies the isolated child Space holding this run.
	ChildSpaceID string
	// PlanDigest is the frozen Plan digest executed by this run.
	PlanDigest string
	// WorkspaceRevision is the workspace revision frozen in the Plan.
	WorkspaceRevision uint64
	// PrimaryOutputStep names the frozen Plan's authoritative primary output step.
	PrimaryOutputStep string
	// Phase is the authoritative lifecycle state.
	Phase RunPhase
	// OutputsVerified is true only when every required output tree was read back
	// and verified readable after terminal Forge Job success.
	OutputsVerified bool
	// FailureReason summarizes why the run failed, canceled, or was denied.
	FailureReason string
	// FailureLogTail holds the bounded tail of the first failing step's log output.
	FailureLogTail string
	// Tasks maps step name to its ledger-derived TaskSnapshot.
	Tasks map[string]*TaskSnapshot
	// Artifacts maps output tree name to its verified TreeManifest when verified.
	Artifacts map[string]*TreeManifest
	// StartedAt is the durable Forge Job creation timestamp.
	StartedAt time.Time
	// FinishedAt is the latest durable task completion timestamp once terminal.
	FinishedAt time.Time
	// UpdatedAt is the latest durable event timestamp observed on this run.
	UpdatedAt time.Time
	// TransitionedAt is when the build service canceled, failed or refused the
	// run or found its worker lost, which the Forge ledger does not record.
	TransitionedAt time.Time
}

// InspectRun reconstructs the complete RunSnapshot of plan from the child Space
// World ledger. It reports PhaseSucceeded ONLY after terminal Forge completion
// AND full read-back verification of every required UnixFS output tree.
func InspectRun(ctx context.Context, ws world.WorldState, plan *Plan) (*RunSnapshot, error) {
	// Require a valid WorldState and Plan before reading the Forge ledger.
	if ws == nil || plan == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "world state and plan are required")
	}
	snap := &RunSnapshot{
		RunID:             plan.RunID,
		JobKey:            plan.JobKey,
		ChildSpaceID:      plan.ChildSpaceID,
		PlanDigest:        plan.PlanDigest,
		WorkspaceRevision: plan.WorkspaceRevision,
		PrimaryOutputStep: plan.PrimaryOutputStep,
		Phase:             PhaseRunning,
		Tasks:             make(map[string]*TaskSnapshot, len(plan.Order)),
		Artifacts:         make(map[string]*TreeManifest),
	}

	// Read the Forge Job object from the child Space ledger.
	job, err := forge_job.LookupJobBody(ctx, ws, plan.JobKey)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup forge job %q", plan.JobKey)
	}
	snap.StartedAt = LatestTime(job.GetTimestamp().AsTime())
	snap.UpdatedAt = snap.StartedAt

	// Inspect every Task declared in the Plan along with cache links, passes, logs, and outputs.
	allTasksComplete := true
	anyCanceled := false
	var firstFailErr string
	var firstFailLogTail string
	var latestTaskFinish time.Time
	for _, name := range plan.Order {
		step := plan.Steps[name]
		tsSnap, err := inspectTask(ctx, ws, step)
		if err != nil {
			return nil, err
		}
		snap.Tasks[name] = tsSnap
		snap.UpdatedAt = LatestTime(snap.UpdatedAt, tsSnap.StartedAt, tsSnap.LastLogAt, tsSnap.FinishedAt)
		latestTaskFinish = LatestTime(latestTaskFinish, tsSnap.FinishedAt)
		if !tsSnap.Complete {
			allTasksComplete = false
		}
		if tsSnap.Canceled {
			anyCanceled = true
			if firstFailErr == "" {
				firstFailErr = tsSnap.FailError
				firstFailLogTail = tsSnap.LogTail
			}
		} else if tsSnap.Failed {
			if firstFailErr == "" {
				firstFailErr = name + ": " + tsSnap.FailError
				firstFailLogTail = tsSnap.LogTail
			}
		}
	}

	// Derive non-terminal or terminal failure/cancel state before verifying outputs.
	if job.GetResult().GetCanceled() || anyCanceled {
		snap.Phase = PhaseCanceled
		snap.FailureReason = firstFailErr
		snap.FailureLogTail = firstFailLogTail
		if snap.FailureReason == "" {
			snap.FailureReason = job.GetResult().GetFailError()
		}
		snap.FinishedAt = latestTaskFinish
		return snap, nil
	}
	if jobFail := job.GetResult().GetFailError(); jobFail != "" || firstFailErr != "" {
		reason := firstFailErr
		if reason == "" {
			reason = jobFail
		}
		snap.Phase = classifyFailurePhase(reason)
		snap.FailureReason = reason
		snap.FailureLogTail = firstFailLogTail
		snap.FinishedAt = latestTaskFinish
		return snap, nil
	}
	if !job.IsComplete() || !allTasksComplete {
		snap.Phase = PhaseRunning
		return snap, nil
	}

	// Verify every declared UnixFS output tree by reading all blocks back before
	// ever reporting PhaseSucceeded (BuildRun.tla NoFalseSuccess invariant).
	snap.Phase = PhaseVerifying
	for _, name := range plan.Order {
		step := plan.Steps[name]
		tsSnap := snap.Tasks[name]
		for _, treeName := range step.OutputTrees {
			ref := tsSnap.OutputRefs[treeName]
			manifest, err := InspectUnixFSTree(ctx, ws, treeName, ref)
			if err != nil {
				snap.Phase = PhaseFailed
				snap.FailureReason = err.Error()
				return snap, nil
			}
			snap.Artifacts[artifactKey(name, treeName)] = manifest
			if name == plan.PrimaryOutputStep && treeName == plan.PrimaryOutputTree {
				snap.Artifacts[treeName] = manifest
			}
		}
	}

	// Validate solve's show-info.json against real Buildroot schema when required.
	if plan.RequireShowInfo {
		solveSnap := snap.Tasks["solve"]
		if solveSnap == nil {
			snap.Phase = PhaseFailed
			snap.FailureReason = errors.Wrap(ErrInvalidShowInfo, "solve step missing").Error()
			return snap, nil
		}
		rawShowInfo, err := ReadBlockOutput(ctx, ws, solveSnap.OutputRefs["show-info.json"])
		if err != nil {
			snap.Phase = PhaseFailed
			snap.FailureReason = errors.Wrapf(ErrInvalidShowInfo, "read show-info.json: %v", err).Error()
			return snap, nil
		}
		if _, err := ValidateRealShowInfo(rawShowInfo, plan.ShowInfoPins); err != nil {
			snap.Phase = PhaseFailed
			snap.FailureReason = err.Error()
			return snap, nil
		}
	}

	// Enforce required downloadable image outputs and binary format headers on
	// the primary artifact tree before ever reporting PhaseSucceeded.
	if len(plan.RequiredOutputs) > 0 && plan.PrimaryOutputTree != "" {
		primary := snap.Artifacts[plan.PrimaryOutputTree]
		if err := VerifyRequiredOutputs(primary, plan.RequiredOutputs); err != nil {
			snap.Phase = PhaseFailed
			snap.FailureReason = err.Error()
			return snap, nil
		}
	}
	if len(plan.RequiredImages) > 0 && plan.PrimaryOutputStep != "" && plan.PrimaryOutputTree != "" {
		primaryTask := snap.Tasks[plan.PrimaryOutputStep]
		var primaryRef *block.BlockRef
		if primaryTask != nil {
			primaryRef = primaryTask.OutputRefs[plan.PrimaryOutputTree]
		}
		if err := VerifyImageRequirements(ctx, ws, plan.PrimaryOutputTree, primaryRef, plan.RequiredImages); err != nil {
			snap.Phase = PhaseFailed
			snap.FailureReason = err.Error()
			return snap, nil
		}
	}
	snap.OutputsVerified = true
	snap.FinishedAt = latestTaskFinish
	snap.Phase = PhaseSucceeded
	return snap, nil
}

// inspectTask loads one Forge Task's state, cache link, passes, logs, and outputs.
func inspectTask(ctx context.Context, ws world.WorldState, step *StepPlan) (*TaskSnapshot, error) {
	// Load the Task body from the child Space ledger.
	task, err := forge_task.LookupTaskBody(ctx, ws, step.TaskKey)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup task %q", step.TaskKey)
	}
	cachedFrom, err := forge_task.LookupTaskCached(ctx, ws, step.TaskKey)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup task cache link %q", step.TaskKey)
	}
	passKeys, err := forge_task.ListTaskPasses(ctx, ws, step.TaskKey)
	if err != nil {
		return nil, errors.Wrapf(err, "list task passes %q", step.TaskKey)
	}

	// Collect execution logs and diagnostic scalar outputs across Passes in sorted
	// key order. Failed Tasks do not copy Execution outputs onto Task.ValueSet, so
	// reading Execution outputs preserves declared log files (solve.log, build.log,
	// pkg.log, assemble.log) while keeping partial output_trees strictly private.
	slices.Sort(passKeys)
	var logs []string
	var lastLogAt, latestExecAt time.Time
	startedAt := LatestTime(task.GetTimestamp().AsTime())
	treeSet := make(map[string]struct{}, len(step.OutputTrees))
	for _, treeName := range step.OutputTrees {
		treeSet[treeName] = struct{}{}
	}
	execDiagRefs := make(map[string]*block.BlockRef)
	for _, passKey := range passKeys {
		execKeys, err := forge_pass.ListPassExecutions(ctx, ws, passKey)
		if err != nil {
			continue
		}
		slices.Sort(execKeys)
		for _, execKey := range execKeys {
			execBody, execObj, err := forge_execution.LookupExecution(ctx, ws, execKey)
			world.ReleaseObjectState(execObj)
			if err != nil || execBody == nil {
				continue
			}
			if execAt := LatestTime(execBody.GetTimestamp().AsTime()); !execAt.IsZero() {
				if startedAt.IsZero() || execAt.Before(startedAt) {
					startedAt = execAt
				}
				latestExecAt = LatestTime(latestExecAt, execAt)
			}
			for _, entry := range execBody.GetLogEntries() {
				logs = append(logs, entry.GetLevel()+": "+entry.GetMessage())
				lastLogAt = LatestTime(lastLogAt, entry.GetTimestamp().AsTime())
			}
			for _, v := range execBody.GetValueSet().GetOutputs() {
				if _, isTree := treeSet[v.GetName()]; isTree {
					continue
				}
				if bktRef, err := v.ToBucketRef(); err == nil && bktRef != nil && !bktRef.GetRootRef().GetEmpty() {
					execDiagRefs[v.GetName()] = bktRef.GetRootRef()
				}
			}
		}
	}

	// Extract published BLOCK_REF outputs and resolved BLOCK_REF inputs from the Task's ValueSet.
	outRefs := make(map[string]*block.BlockRef)
	for _, v := range task.GetValueSet().GetOutputs() {
		if bktRef, err := v.ToBucketRef(); err == nil && bktRef != nil && !bktRef.GetRootRef().GetEmpty() {
			outRefs[v.GetName()] = bktRef.GetRootRef()
		}
	}
	inRefs := make(map[string]*block.BlockRef)
	for _, v := range task.GetValueSet().GetInputs() {
		if bktRef, err := v.ToBucketRef(); err == nil && bktRef != nil && !bktRef.GetRootRef().GetEmpty() {
			inRefs[v.GetName()] = bktRef.GetRootRef()
		}
	}
	for name, ref := range execDiagRefs {
		if _, exists := outRefs[name]; !exists {
			outRefs[name] = ref
		}
	}

	// Read a bounded diagnostic log tail from the declared .log output when
	// present, falling back to Execution log entries.
	logTail := readTaskLogTail(ctx, ws, step.OutputFiles, outRefs, logs)
	res := task.GetResult()
	var finishedAt time.Time
	if task.IsComplete() {
		finishedAt = LatestTime(lastLogAt, latestExecAt, startedAt)
	}
	return &TaskSnapshot{
		Name:           step.Name,
		TaskKey:        step.TaskKey,
		State:          task.GetTaskState().String(),
		CachedFromTask: cachedFrom,
		PassCount:      len(passKeys),
		Complete:       task.IsComplete(),
		Failed:         res.GetFailError() != "" && !res.GetCanceled(),
		Canceled:       res.GetCanceled(),
		FailError:      res.GetFailError(),
		Logs:           logs,
		LogTail:        logTail,
		OutputRefs:     outRefs,
		InputRefs:      inRefs,
		StartedAt:      startedAt,
		FinishedAt:     finishedAt,
		LastLogAt:      lastLogAt,
	}, nil
}

// classifyFailurePhase distinguishes policy/consent denial from compile errors.
func classifyFailurePhase(reason string) RunPhase {
	lower := strings.ToLower(reason)
	if strings.Contains(lower, strings.ToLower(forge_sandbox.ErrPolicyDenied.Error())) ||
		strings.Contains(lower, "policy denied") ||
		strings.Contains(lower, "access denied") ||
		strings.Contains(lower, "consent") ||
		strings.Contains(lower, strings.ToLower(forge_sandbox.ErrBackendUnavailable.Error())) {
		return PhaseAccessDenied
	}
	return PhaseFailed
}

// readTaskLogTail reads the bounded tail of the first present declared .log
// output file for a task, falling back to the bounded tail of execution logs.
func readTaskLogTail(
	ctx context.Context,
	ws world.WorldState,
	outputFiles []string,
	outRefs map[string]*block.BlockRef,
	execLogs []string,
) string {
	// Prefer a declared .log output file (solve.log, build.log, pkg.log, assemble.log).
	for _, name := range outputFiles {
		if !strings.HasSuffix(name, ".log") {
			continue
		}
		ref := outRefs[name]
		if ref == nil || ref.GetEmpty() {
			continue
		}
		raw, err := ReadBlockOutput(ctx, ws, ref)
		if err != nil || len(raw) == 0 {
			continue
		}
		return boundLogTail(string(raw), MaxLogTailBytes)
	}
	if len(execLogs) == 0 {
		return ""
	}
	return boundLogTail(strings.Join(execLogs, "\n"), MaxLogTailBytes)
}

// boundLogTail trims s to at most maxBytes from the end on a UTF-8 boundary,
// prepending logTailTruncatedPrefix when earlier bytes were dropped.
func boundLogTail(s string, maxBytes int) string {
	// Return unmodified when already within budget.
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	budget := maxBytes - len(logTailTruncatedPrefix)
	if budget <= 0 {
		return s[len(s)-maxBytes:]
	}
	start := len(s) - budget
	for start < len(s) && (s[start]&0xc0) == 0x80 {
		start++
	}
	return logTailTruncatedPrefix + s[start:]
}

// artifactKey scopes an output tree manifest by step and output tree name.
func artifactKey(stepName, treeName string) string {
	return stepName + "/" + treeName
}

// LatestTime returns the latest recorded time in values, or the zero time when
// none is recorded. A nil or empty protobuf Timestamp converts to the Unix
// epoch, so a time at or before the epoch counts as not recorded.
func LatestTime(values ...time.Time) time.Time {
	// Start at the epoch so only recorded times replace it.
	epoch := time.Unix(0, 0)
	latest := epoch
	for _, v := range values {
		if v.After(latest) {
			latest = v
		}
	}

	// Report the zero time when no value was recorded.
	if latest.Equal(epoch) {
		return time.Time{}
	}
	return latest
}
