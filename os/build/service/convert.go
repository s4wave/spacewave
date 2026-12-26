package os_build_service

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// buildModeFromProto converts a protobuf BuildMode enum to os_build.BuildMode.
func buildModeFromProto(mode BuildMode) (os_build.BuildMode, error) {
	switch mode {
	case BuildMode_BUILD_MODE_WHOLE:
		return os_build.BuildModeWhole, nil
	case BuildMode_BUILD_MODE_GRAPH:
		return os_build.BuildModeGraph, nil
	default:
		return "", errors.Wrapf(os_build.ErrInvalidSpec, "unsupported build mode %s", mode.String())
	}
}

// buildModeToProto converts os_build.BuildMode to its protobuf BuildMode enum.
func buildModeToProto(mode os_build.BuildMode) BuildMode {
	switch mode {
	case os_build.BuildModeWhole:
		return BuildMode_BUILD_MODE_WHOLE
	case os_build.BuildModeGraph:
		return BuildMode_BUILD_MODE_GRAPH
	default:
		return BuildMode_BUILD_MODE_UNKNOWN
	}
}

// phaseToProto converts os_build.RunPhase to its protobuf RunPhase enum.
func phaseToProto(phase os_build.RunPhase) RunPhase {
	switch phase {
	case os_build.PhasePlanned:
		return RunPhase_RUN_PHASE_PLANNED
	case os_build.PhaseRunning:
		return RunPhase_RUN_PHASE_RUNNING
	case os_build.PhaseVerifying:
		return RunPhase_RUN_PHASE_VERIFYING
	case os_build.PhaseSucceeded:
		return RunPhase_RUN_PHASE_SUCCEEDED
	case os_build.PhaseFailed:
		return RunPhase_RUN_PHASE_FAILED
	case os_build.PhaseCanceled:
		return RunPhase_RUN_PHASE_CANCELED
	case os_build.PhaseAccessDenied:
		return RunPhase_RUN_PHASE_ACCESS_DENIED
	case os_build.PhaseWorkerLost:
		return RunPhase_RUN_PHASE_WORKER_LOST
	case os_build.PhaseStale:
		return RunPhase_RUN_PHASE_STALE
	default:
		return RunPhase_RUN_PHASE_UNKNOWN
	}
}

// isTerminalPhase reports whether phase represents a terminal build run state.
func isTerminalPhase(phase RunPhase) bool {
	switch phase {
	case RunPhase_RUN_PHASE_SUCCEEDED,
		RunPhase_RUN_PHASE_FAILED,
		RunPhase_RUN_PHASE_CANCELED,
		RunPhase_RUN_PHASE_ACCESS_DENIED,
		RunPhase_RUN_PHASE_WORKER_LOST,
		RunPhase_RUN_PHASE_STALE:
		return true
	default:
		return false
	}
}

// previewToProto converts an os_build_showinfo.PreviewPlan to BuildPreview.
func previewToProto(preview *os_build_showinfo.PreviewPlan) *BuildPreview {
	// Return nil when no package preview was generated (for example, whole mode).
	if preview == nil {
		return nil
	}

	// Convert every PreviewNode in deterministic topological order.
	nodes := make([]*PreviewNode, 0, len(preview.Nodes))
	allDurationKnown := len(preview.Nodes) > 0
	var totalDuration int64
	for _, n := range preview.Nodes {
		if n == nil {
			continue
		}
		if !n.EstimatedDurationKnown {
			allDurationKnown = false
		} else {
			totalDuration += n.EstimatedDurationSeconds
		}
		nodes = append(nodes, previewNodeToProto(n))
	}
	if !allDurationKnown {
		totalDuration = 0
	}

	// Convert required downloads and assembly steps.
	downloads := make([]*DownloadRequirement, 0, len(preview.RequiredDownloads))
	for _, dl := range preview.RequiredDownloads {
		downloads = append(downloads, downloadReqToProto(dl))
	}
	assembly := make([]*AssemblyStep, 0, len(preview.AssemblySteps))
	for _, step := range preview.AssemblySteps {
		assembly = append(assembly, &AssemblyStep{
			Name:          step.Name,
			Kind:          step.Kind,
			InputPackages: slices.Clone(step.Inputs),
			ExternalHook:  step.Kind == "hook",
		})
	}
	return &BuildPreview{
		GraphDigest:              preview.GraphDigest,
		PlanDigest:               preview.PlanDigest,
		Nodes:                    nodes,
		RemovedPackages:          slices.Clone(preview.RemovedPackages),
		RequiredDownloads:        downloads,
		AssemblySteps:            assembly,
		ReuseCount:               clampUint32(preview.ReuseCount),
		BuildCount:               clampUint32(preview.BuildCount),
		EstimatedDurationKnown:   allDurationKnown,
		EstimatedDurationSeconds: totalDuration,
	}
}

// previewNodeToProto converts one os_build_showinfo.PreviewNode to PreviewNode.
func previewNodeToProto(n *os_build_showinfo.PreviewNode) *PreviewNode {
	// Convert invalidation reasons, dependency paths, and download declarations.
	reasons := make([]InvalidationReason, 0, len(n.Reasons))
	for _, r := range n.Reasons {
		reasons = append(reasons, invalidationReasonToProto(r))
	}
	whyNeeded := make([]*DependencyPath, 0, len(n.WhyNeeded))
	for _, chain := range n.WhyNeeded {
		whyNeeded = append(whyNeeded, &DependencyPath{Packages: slices.Clone(chain)})
	}
	downloads := make([]*DownloadRequirement, 0, len(n.Downloads))
	for _, dl := range n.Downloads {
		downloads = append(downloads, downloadReqToProto(dl))
	}

	// Map cached artifact evidence and the reuse/build action enum.
	var cached *CachedArtifactRef
	if n.Cached != nil {
		cached = &CachedArtifactRef{
			ReuseKey:     n.Cached.ReuseKey,
			TaskKey:      n.Cached.TaskKey,
			OutputRef:    n.Cached.OutputRootRef,
			OutputDigest: n.Cached.OutputDigest,
			Verified:     n.Cached.OutputRootRef != "" && n.Cached.OutputDigest != "",
		}
	}
	action := PreviewAction_PREVIEW_ACTION_BUILD
	if n.Action == os_build_showinfo.PreviewActionReuse {
		action = PreviewAction_PREVIEW_ACTION_REUSE
	}
	return &PreviewNode{
		Name:                     n.Name,
		Type:                     n.Type,
		Virtual:                  n.Virtual,
		Version:                  n.Version,
		ReuseKey:                 n.ReuseKey,
		Action:                   action,
		Reasons:                  reasons,
		Cached:                   cached,
		DirectPredecessors:       slices.Clone(n.DirectPredecessors),
		Invalidates:              slices.Clone(n.Invalidates),
		WhyNeeded:                whyNeeded,
		Downloads:                downloads,
		EstimatedDurationKnown:   n.EstimatedDurationKnown,
		EstimatedDurationSeconds: n.EstimatedDurationSeconds,
	}
}

// downloadReqToProto converts one os_build_showinfo.DownloadRequirement.
func downloadReqToProto(dl os_build_showinfo.DownloadRequirement) *DownloadRequirement {
	return &DownloadRequirement{
		PackageName: dl.Package,
		Filename:    dl.Source,
		Source:      dl.Source,
		Uris:        slices.Clone(dl.URIs),
	}
}

// invalidationReasonToProto maps os_build_showinfo.InvalidationReason to protobuf.
func invalidationReasonToProto(r os_build_showinfo.InvalidationReason) InvalidationReason {
	switch r {
	case os_build_showinfo.ReasonGlobalConfigChanged:
		return InvalidationReason_INVALIDATION_REASON_GLOBAL_CONFIG_CHANGED
	case os_build_showinfo.ReasonBuildEnvChanged:
		return InvalidationReason_INVALIDATION_REASON_BUILD_ENV_CHANGED
	case os_build_showinfo.ReasonPackageInputChanged:
		return InvalidationReason_INVALIDATION_REASON_PACKAGE_INPUT_CHANGED
	case os_build_showinfo.ReasonPatchChanged:
		return InvalidationReason_INVALIDATION_REASON_PATCH_CHANGED
	case os_build_showinfo.ReasonPredecessorChanged:
		return InvalidationReason_INVALIDATION_REASON_PREDECESSOR_CHANGED
	case os_build_showinfo.ReasonNewPackage:
		return InvalidationReason_INVALIDATION_REASON_NEW_PACKAGE
	case os_build_showinfo.ReasonNoCacheEntry:
		return InvalidationReason_INVALIDATION_REASON_NO_CACHE_ENTRY
	default:
		return InvalidationReason_INVALIDATION_REASON_UNKNOWN
	}
}

// manifestToProto converts an os_build.TreeManifest to ArtifactTreeManifest.
func manifestToProto(m *os_build.TreeManifest) *ArtifactTreeManifest {
	// Skip nil manifests cleanly.
	if m == nil {
		return nil
	}

	// Copy sorted file and symlink entries into the protobuf manifest.
	entries := make([]*ArtifactEntry, 0, len(m.Entries))
	for _, e := range m.Entries {
		entries = append(entries, &ArtifactEntry{
			Path:          e.Path,
			Size:          e.Size,
			Mode:          uint32(e.Mode),
			Sha256:        e.SHA256,
			SymlinkTarget: e.SymlinkTarget,
		})
	}
	return &ArtifactTreeManifest{
		Name:       m.Name,
		RootRef:    m.RootRef,
		EntryCount: clampUint32(m.EntryCount),
		TotalBytes: m.TotalBytes,
		Digest:     m.Digest,
		Entries:    entries,
	}
}

// runSnapshotToProto projects an os_build.RunSnapshot plus run metadata into
// a deterministic BuildRunSnapshot with typed terminal oneof evidence and
// granted promote_targets.
func runSnapshotToProto(
	plan *os_build.Plan,
	snap *os_build.RunSnapshot,
	deviceKey string,
	workerKey string,
	clusterKey string,
	promoteTargets []string,
	promotedTargets []string,
	updatedAt time.Time,
) *BuildRunSnapshot {
	// Populate base identity, mode, digests, granted promote targets, and preview.
	out := &BuildRunSnapshot{
		DeviceKey:      deviceKey,
		WorkerKey:      workerKey,
		ClusterKey:     clusterKey,
		PromoteTargets: slices.Clone(promoteTargets),
		UpdatedAt:      timestamp.New(deriveSnapshotUpdatedAt(plan, snap, updatedAt)),
	}
	if plan != nil {
		out.RunId = plan.RunID
		out.JobKey = plan.JobKey
		out.ChildSpaceId = plan.ChildSpaceID
		out.WorkspaceKey = plan.WorkspaceKey
		out.WorkspaceRevision = plan.WorkspaceRevision
		out.Mode = buildModeToProto(plan.Mode)
		out.PlanDigest = plan.PlanDigest
		out.InputDigest = plan.InputDigest
		out.Preview = previewToProto(plan.Preview)
		out.RequiredOutputs = slices.Clone(plan.RequiredOutputs)
	}
	if snap != nil {
		applyRunSnapshotFields(out, snap)
	}

	// Emit tasks in deterministic Plan.Order and artifacts sorted by name.
	appendSortedTasksAndArtifacts(out, plan, snap)

	// Attach the typed oneof outcome matching Phase.
	attachOutcome(out, plan, snap, promotedTargets)
	return out
}

// deriveSnapshotUpdatedAt returns the latest durable event timestamp on snap
// (max of run and task start, finish, and last-log timestamps), falling back to
// plan.CreatedAt and finally to fallback when no durable timestamp is present.
func deriveSnapshotUpdatedAt(
	plan *os_build.Plan,
	snap *os_build.RunSnapshot,
	fallback time.Time,
) time.Time {
	// Collect the latest durable run or task timestamp recorded on snap.
	var latest time.Time
	consider := func(t time.Time) {
		if !t.IsZero() && t.After(latest) {
			latest = t
		}
	}
	if snap != nil {
		consider(snap.UpdatedAt)
		consider(snap.FinishedAt)
		consider(snap.StartedAt)
		for _, ts := range snap.Tasks {
			if ts == nil {
				continue
			}
			consider(ts.StartedAt)
			consider(ts.FinishedAt)
			consider(ts.LastLogAt)
		}
	}

	// Fall back to plan creation time, then caller fallback, when snap has none.
	if latest.IsZero() && plan != nil && !plan.CreatedAt.IsZero() {
		latest = plan.CreatedAt
	}
	if latest.IsZero() {
		latest = fallback
	}
	return latest
}

// applyRunSnapshotFields overlays observed run state fields from snap onto out.
func applyRunSnapshotFields(out *BuildRunSnapshot, snap *os_build.RunSnapshot) {
	// Copy non-empty run identity and digest overrides from snap.
	if snap.RunID != "" {
		out.RunId = snap.RunID
	}
	if snap.JobKey != "" {
		out.JobKey = snap.JobKey
	}
	if snap.ChildSpaceID != "" {
		out.ChildSpaceId = snap.ChildSpaceID
	}
	if snap.PlanDigest != "" {
		out.PlanDigest = snap.PlanDigest
	}

	// Copy workspace revision, phase, verification status, and failure reason.
	if snap.WorkspaceRevision > 0 {
		out.WorkspaceRevision = snap.WorkspaceRevision
	}
	out.Phase = phaseToProto(snap.Phase)
	out.OutputsVerified = snap.OutputsVerified
	out.FailureReason = snap.FailureReason
}

// appendSortedTasksAndArtifacts attaches ordered TaskSnapshots and sorted
// TreeManifests from snap onto out.
func appendSortedTasksAndArtifacts(out *BuildRunSnapshot, plan *os_build.Plan, snap *os_build.RunSnapshot) {
	// Emit tasks in frozen Plan topological order.
	if plan != nil && snap != nil {
		out.Tasks = make([]*BuildTaskSnapshot, 0, len(plan.Order))
		for _, name := range plan.Order {
			ts := snap.Tasks[name]
			if ts == nil {
				continue
			}
			var kind string
			if step := plan.Steps[name]; step != nil {
				kind = string(step.Kind)
			}
			out.Tasks = append(out.Tasks, taskSnapshotToProto(ts, kind))
		}
	}

	// Emit verified artifact tree manifests sorted by name.
	if snap != nil && len(snap.Artifacts) > 0 {
		names := make([]string, 0, len(snap.Artifacts))
		for name := range snap.Artifacts {
			names = append(names, name)
		}
		slices.Sort(names)
		out.Artifacts = make([]*ArtifactTreeManifest, 0, len(names))
		for _, name := range names {
			out.Artifacts = append(out.Artifacts, manifestToProto(snap.Artifacts[name]))
		}
	}
}

// taskSnapshotToProto converts one os_build.TaskSnapshot with sorted outputs.
func taskSnapshotToProto(ts *os_build.TaskSnapshot, kind string) *BuildTaskSnapshot {
	// Sort published output names for deterministic protobuf encoding.
	outNames := make([]string, 0, len(ts.OutputRefs))
	for name := range ts.OutputRefs {
		outNames = append(outNames, name)
	}
	slices.Sort(outNames)

	// Convert sorted output refs into TaskOutputRef messages.
	outputs := make([]*TaskOutputRef, 0, len(outNames))
	for _, name := range outNames {
		ref := ts.OutputRefs[name]
		if ref != nil && !ref.GetEmpty() {
			outputs = append(outputs, &TaskOutputRef{Name: name, RootRef: ref.MarshalString()})
		}
	}

	// Sort resolved input names for deterministic protobuf encoding.
	inNames := make([]string, 0, len(ts.InputRefs))
	for name := range ts.InputRefs {
		inNames = append(inNames, name)
	}
	slices.Sort(inNames)
	inputs := make([]*TaskInputRef, 0, len(inNames))
	for _, name := range inNames {
		ref := ts.InputRefs[name]
		if ref != nil && !ref.GetEmpty() {
			inputs = append(inputs, &TaskInputRef{
				Name:    name,
				Kind:    "pinned",
				RootRef: ref.MarshalString(),
			})
		}
	}
	return &BuildTaskSnapshot{
		Name:           ts.Name,
		TaskKey:        ts.TaskKey,
		Kind:           kind,
		State:          ts.State,
		CachedFromTask: ts.CachedFromTask,
		PassCount:      clampUint32(ts.PassCount),
		Complete:       ts.Complete,
		Failed:         ts.Failed,
		Canceled:       ts.Canceled,
		FailError:      ts.FailError,
		Logs:           boundSnapshotTaskLogs(ts.Logs),
		Outputs:        outputs,
		Inputs:         inputs,
	}
}

const (
	// maxSnapshotTaskLogLines caps per-task log preview lines embedded in
	// BuildRunSnapshot; full task logs stream via WatchBuildTaskLogs.
	maxSnapshotTaskLogLines = 32
	// maxSnapshotTaskLogLineBytes bounds a single compiler command line in
	// BuildRunSnapshot so a 217+ task graph stays well below the 10 MB SRPC cap.
	maxSnapshotTaskLogLineBytes = 512
	// maxSnapshotTaskLogBytes bounds total log preview bytes per task.
	maxSnapshotTaskLogBytes = 4096
)

// boundSnapshotTaskLogs splits log entries on newlines and returns the bounded
// chronological tail of whole lines within maxSnapshotTaskLogLines and
// maxSnapshotTaskLogBytes. Only a single line that exceeds
// maxSnapshotTaskLogLineBytes on its own is truncated, on a rune boundary, with
// "...".
func boundSnapshotTaskLogs(logs []string) []string {
	// Return nil immediately when the task has no recorded logs.
	if len(logs) == 0 {
		return nil
	}

	// Walk entries and their newline-delimited lines from the end while staying
	// within the line count and total byte budgets.
	tail := make([]string, 0, min(len(logs), maxSnapshotTaskLogLines))
	totalBytes := 0
	for i := len(logs) - 1; i >= 0 && len(tail) < maxSnapshotTaskLogLines; i-- {
		parts := strings.Split(strings.TrimSuffix(logs[i], "\n"), "\n")
		for j := len(parts) - 1; j >= 0 && len(tail) < maxSnapshotTaskLogLines; j-- {
			line := strings.TrimSuffix(parts[j], "\r")
			if len(line) > maxSnapshotTaskLogLineBytes {
				// Cut before the rune that crosses the limit so the text stays valid UTF-8.
				end := maxSnapshotTaskLogLineBytes - len("...")
				for end > 0 && !utf8.RuneStart(line[end]) {
					end--
				}
				line = line[:end] + "..."
			}
			if len(tail) > 0 && totalBytes+len(line) > maxSnapshotTaskLogBytes {
				slices.Reverse(tail)
				return tail
			}
			tail = append(tail, line)
			totalBytes += len(line)
		}
	}
	slices.Reverse(tail)
	return tail
}

// attachOutcome populates the BuildRunSnapshot.Outcome oneof matching out.Phase.
func attachOutcome(
	out *BuildRunSnapshot,
	plan *os_build.Plan,
	snap *os_build.RunSnapshot,
	promotedTargets []string,
) {
	switch out.Phase {
	case RunPhase_RUN_PHASE_SUCCEEDED:
		attachSucceededOutcome(out, plan, snap, promotedTargets)
	case RunPhase_RUN_PHASE_FAILED:
		attachFailedOutcome(out)
	case RunPhase_RUN_PHASE_CANCELED:
		out.Outcome = &BuildRunSnapshot_Canceled{
			Canceled: &RunOutcomeCanceled{Reason: out.FailureReason},
		}
	case RunPhase_RUN_PHASE_ACCESS_DENIED:
		out.Outcome = &BuildRunSnapshot_AccessDenied{
			AccessDenied: &RunOutcomeAccessDenied{Reason: out.FailureReason},
		}
	case RunPhase_RUN_PHASE_WORKER_LOST:
		out.Outcome = &BuildRunSnapshot_WorkerLost{
			WorkerLost: &RunOutcomeWorkerLost{
				Reason:    out.FailureReason,
				DeviceKey: out.DeviceKey,
				WorkerKey: out.WorkerKey,
			},
		}
	case RunPhase_RUN_PHASE_STALE:
		out.Outcome = &BuildRunSnapshot_Stale{
			Stale: &RunOutcomeStale{
				Reason:             out.FailureReason,
				PlannedRevision:    out.WorkspaceRevision,
				PlannedInputDigest: out.InputDigest,
			},
		}
	}
}

// attachSucceededOutcome enforces NoFalseSuccess and populates RunOutcomeSucceeded.
func attachSucceededOutcome(
	out *BuildRunSnapshot,
	plan *os_build.Plan,
	snap *os_build.RunSnapshot,
	promotedTargets []string,
) {
	// Refuse RUN_PHASE_SUCCEEDED unless outputs passed read-back verification.
	if !out.OutputsVerified {
		out.Phase = RunPhase_RUN_PHASE_FAILED
		out.FailureReason = "outputs not verified"
		out.Outcome = &BuildRunSnapshot_Failed{
			Failed: &RunOutcomeFailed{Reason: out.FailureReason},
		}
		return
	}

	// Collect primary artifact metadata and sorted promoted target keys.
	var primaryStep, primaryTree, primaryDigest string
	if plan != nil {
		primaryStep = plan.PrimaryOutputStep
		primaryTree = plan.PrimaryOutputTree
	}
	if snap != nil && primaryTree != "" {
		if m := snap.Artifacts[primaryTree]; m != nil {
			primaryDigest = m.Digest
		}
	}
	sortedPromoted := slices.Clone(promotedTargets)
	slices.Sort(sortedPromoted)
	out.Outcome = &BuildRunSnapshot_Succeeded{
		Succeeded: &RunOutcomeSucceeded{
			PrimaryOutputStep:     primaryStep,
			PrimaryOutputTree:     primaryTree,
			PrimaryManifestDigest: primaryDigest,
			VerifiedArtifactCount: clampUint32(len(out.Artifacts)),
			PromotedTargets:       sortedPromoted,
		},
	}
}

// attachFailedOutcome populates RunOutcomeFailed with the first failing task and log tail.
func attachFailedOutcome(out *BuildRunSnapshot) {
	failed := &RunOutcomeFailed{Reason: out.FailureReason}
	for _, ts := range out.Tasks {
		if ts.GetFailed() {
			failed.FailedTaskName = ts.GetName()
			failed.FailedTaskKey = ts.GetTaskKey()
			logs := ts.GetLogs()
			if len(logs) > 20 {
				logs = logs[len(logs)-20:]
			}
			failed.LogTail = slices.Clone(logs)
			break
		}
	}
	out.Outcome = &BuildRunSnapshot_Failed{Failed: failed}
}

// clampUint32 safely converts a non-negative int count into uint32.
func clampUint32(n int) uint32 {
	if n <= 0 {
		return 0
	}
	if n > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(n)
}

// sortSnapshotsNewestFirst orders snapshots by UpdatedAt descending, then RunId.
func sortSnapshotsNewestFirst(snaps []*BuildRunSnapshot) {
	slices.SortFunc(snaps, func(a, b *BuildRunSnapshot) int {
		// Compare snapshot timestamps newest-first, breaking ties by RunId.
		at := a.GetUpdatedAt().AsTime()
		bt := b.GetUpdatedAt().AsTime()
		if at.After(bt) {
			return -1
		}
		if bt.After(at) {
			return 1
		}
		return cmp.Compare(b.GetRunId(), a.GetRunId())
	})
}
