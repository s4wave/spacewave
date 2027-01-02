package os_build_service

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// runRecordKey returns the disposable child Space World key storing runID's
// reconnect metadata.
func runRecordKey(runID string) string {
	return "os/build/run/" + strings.TrimSpace(runID)
}

// buildRunRecord constructs a durable BuildRunRecord for storage inside the
// disposable child Space World (never written to the parent Space).
func buildRunRecord(
	plan *os_build.Plan,
	parentSpaceID string,
	deviceKey string,
	workerKey string,
	clusterKey string,
	promoteTargets []string,
	requiresSystemSourcesHandoff bool,
	createdAt time.Time,
) *BuildRunRecord {
	// Capture ordered step metadata so WatchBuildRun can reconstruct Plan on reconnect.
	steps := make([]*BuildStepRecord, 0, len(plan.Order))
	for _, name := range plan.Order {
		sp := plan.Steps[name]
		if sp == nil {
			continue
		}
		steps = append(steps, &BuildStepRecord{
			Name:        sp.Name,
			Kind:        string(sp.Kind),
			TaskKey:     sp.TaskKey,
			OutputTrees: slices.Clone(sp.OutputTrees),
			OutputFiles: slices.Clone(sp.OutputFiles),
		})
	}

	// Persist binary image header requirements so reconnect enforces the same checks.
	reqImages := make([]*ImageRequirementRecord, 0, len(plan.RequiredImages))
	for _, img := range plan.RequiredImages {
		reqImages = append(reqImages, &ImageRequirementRecord{
			Path:     img.Path,
			Format:   string(img.Format),
			MinBytes: img.MinBytes,
		})
	}

	// Build the immutable record with sorted promote targets.
	sortedPromote := slices.Clone(promoteTargets)
	slices.Sort(sortedPromote)
	return &BuildRunRecord{
		RunId:                        plan.RunID,
		JobKey:                       plan.JobKey,
		ChildSpaceId:                 plan.ChildSpaceID,
		ParentSpaceId:                parentSpaceID,
		WorkspaceKey:                 plan.WorkspaceKey,
		WorkspaceRevision:            plan.WorkspaceRevision,
		Mode:                         buildModeToProto(plan.Mode),
		PlanDigest:                   plan.PlanDigest,
		InputDigest:                  plan.InputDigest,
		DeviceKey:                    deviceKey,
		WorkerKey:                    workerKey,
		ClusterKey:                   clusterKey,
		PrimaryOutputStep:            plan.PrimaryOutputStep,
		PrimaryOutputTree:            plan.PrimaryOutputTree,
		RequiredOutputs:              slices.Clone(plan.RequiredOutputs),
		PromoteTargets:               sortedPromote,
		Preview:                      previewToProto(plan.Preview),
		Steps:                        steps,
		CreatedAt:                    timestamp.New(createdAt),
		RequiresSystemSourcesHandoff: requiresSystemSourcesHandoff,
		RequiresGraphAudit:           plan.Mode == os_build.BuildModeGraph,
		RequiredImages:               reqImages,
		RequireShowInfo:              plan.RequireShowInfo,
		ShowInfoPins:                 showInfoPinsToProto(plan.ShowInfoPins),
	}
}

// planFromRunRecord reconstructs the read-only os_build.Plan projection needed
// by InspectRunState and InspectUnixFSTree after a daemon restart or reconnect.
func planFromRunRecord(rec *BuildRunRecord) *os_build.Plan {
	// Return nil when no persisted run record is supplied.
	if rec == nil {
		return nil
	}

	// Rebuild step order and StepPlan entries from the persisted record.
	mode, _ := buildModeFromProto(rec.GetMode())
	order := make([]string, 0, len(rec.GetSteps()))
	steps := make(map[string]*os_build.StepPlan, len(rec.GetSteps()))
	for _, sr := range rec.GetSteps() {
		name := sr.GetName()
		order = append(order, name)
		steps[name] = &os_build.StepPlan{
			Name:        name,
			Kind:        os_build.StepKind(sr.GetKind()),
			TaskKey:     sr.GetTaskKey(),
			OutputTrees: slices.Clone(sr.GetOutputTrees()),
			OutputFiles: slices.Clone(sr.GetOutputFiles()),
		}
	}

	// Restore persisted image requirements, deriving fail-closed defaults for
	// older records written before RequiredImages persistence existed.
	reqOutputs := slices.Clone(rec.GetRequiredOutputs())
	reqImages := make([]os_build.ImageRequirement, 0, len(rec.GetRequiredImages()))
	for _, img := range rec.GetRequiredImages() {
		reqImages = append(reqImages, os_build.ImageRequirement{
			Path:     img.GetPath(),
			Format:   os_build.ImageFormat(img.GetFormat()),
			MinBytes: img.GetMinBytes(),
		})
	}
	if len(reqImages) == 0 && len(reqOutputs) > 0 {
		reqImages = deriveImageRequirements(reqOutputs)
	}
	return &os_build.Plan{
		RunID:             rec.GetRunId(),
		CreatedAt:         os_build.LatestTime(rec.GetCreatedAt().AsTime()),
		JobKey:            rec.GetJobKey(),
		Mode:              mode,
		WorkspaceKey:      rec.GetWorkspaceKey(),
		WorkspaceRevision: rec.GetWorkspaceRevision(),
		InputDigest:       rec.GetInputDigest(),
		PlanDigest:        rec.GetPlanDigest(),
		ChildSpaceID:      rec.GetChildSpaceId(),
		PrimaryOutputStep: rec.GetPrimaryOutputStep(),
		PrimaryOutputTree: rec.GetPrimaryOutputTree(),
		RequiredOutputs:   reqOutputs,
		RequiredImages:    reqImages,
		RequireShowInfo:   rec.GetRequireShowInfo(),
		ShowInfoPins:      showInfoPinsFromProto(rec.GetShowInfoPins()),
		Order:             order,
		Steps:             steps,
	}
}

// showInfoPinsToProto converts os_build_showinfo.BuildPins into a durable
// ShowInfoPinsRecord for child Space World persistence.
func showInfoPinsToProto(pins *os_build_showinfo.BuildPins) *ShowInfoPinsRecord {
	// Skip when no show-info pins are attached to the plan.
	if pins == nil {
		return nil
	}
	return &ShowInfoPinsRecord{
		GlobalConfigDigest:   pins.GlobalConfigDigest,
		BuildrootRevision:    pins.BuildrootRevision,
		SkiffosRevision:      pins.SkiffOSRevision,
		ContainerImageDigest: pins.ContainerImageDigest,
		BuildEnvDigest:       pins.BuildEnvDigest,
		ResolverVersion:      pins.ResolverVersion,
		PackageConfigDigests: maps.Clone(pins.PackageConfigDigests),
		PatchDigests:         maps.Clone(pins.PatchDigests),
		HashFileDigests:      maps.Clone(pins.HashFileDigests),
		SourceDigests:        maps.Clone(pins.SourceDigests),
	}
}

// showInfoPinsFromProto reconstructs os_build_showinfo.BuildPins from a
// persisted ShowInfoPinsRecord without using raw nil checks on sub-messages.
func showInfoPinsFromProto(rec *ShowInfoPinsRecord) *os_build_showinfo.BuildPins {
	// Treat empty serialized sub-messages as absent show-info pins.
	if rec.SizeVT() == 0 {
		return nil
	}
	return &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   rec.GetGlobalConfigDigest(),
		BuildrootRevision:    rec.GetBuildrootRevision(),
		SkiffOSRevision:      rec.GetSkiffosRevision(),
		ContainerImageDigest: rec.GetContainerImageDigest(),
		BuildEnvDigest:       rec.GetBuildEnvDigest(),
		ResolverVersion:      rec.GetResolverVersion(),
		PackageConfigDigests: maps.Clone(rec.GetPackageConfigDigests()),
		PatchDigests:         maps.Clone(rec.GetPatchDigests()),
		HashFileDigests:      maps.Clone(rec.GetHashFileDigests()),
		SourceDigests:        maps.Clone(rec.GetSourceDigests()),
	}
}

// storeBuildRunRecord writes rec and its BuildRunRecord World TypeID
// atomically into childEngine under os/build/run/<run_id>.
func storeBuildRunRecord(ctx context.Context, childEngine world.Engine, rec *BuildRunRecord) error {
	if childEngine == nil || rec == nil || strings.TrimSpace(rec.GetRunId()) == "" {
		return errors.Wrap(os_build.ErrInvalidSpec, "child engine and run record are required")
	}
	return world.ExecTransaction(ctx, childEngine, true, func(ctx context.Context, ws world.WorldState) error {
		return writeBuildRunRecord(ctx, ws, rec)
	})
}

// writeBuildRunRecord creates or replaces rec and its World TypeID in ws.
func writeBuildRunRecord(ctx context.Context, ws world.WorldState, rec *BuildRunRecord) error {
	// Check whether the record object already exists in the child Space World.
	key := runRecordKey(rec.GetRunId())
	existing, exists, err := ws.GetObject(ctx, key)
	world.ReleaseObjectState(existing)
	if err != nil {
		return err
	}

	// Create the record object or replace its block.
	if !exists {
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(rec, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
	} else {
		_, _, err = world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
			bcs.ClearAllRefs()
			bcs.SetBlock(rec, true)
			return nil
		})
		if err != nil {
			return err
		}
	}

	// Record BuildRunRecordTypeID atomically in the same transaction so
	// BuildRunRecordViewer and typed queries dispatch cleanly on create and update.
	return world_types.SetObjectType(ctx, ws, key, BuildRunRecordTypeID)
}

// updateBuildRunRecord loads the run's record, verifies its parent Space, and
// stores what update changed, all in one write transaction, so an update that
// runs at the same time is kept. update returns false to store nothing. It runs
// once on the current record, so a record that needs no change opens no write
// transaction, then once in each attempt of the transaction.
func updateBuildRunRecord(
	ctx context.Context,
	childEngine world.Engine,
	runID string,
	expectedParentSpaceID string,
	update func(rec *BuildRunRecord) bool,
) error {
	// Stop when the current record needs no change.
	current, err := loadBuildRunRecord(ctx, world.NewEngineWorldState(childEngine, false), runID, expectedParentSpaceID, "")
	if err != nil {
		return err
	}
	if !update(current.CloneVT()) {
		return nil
	}

	// Load the record again and replace it in one write transaction.
	return world.ExecTransaction(ctx, childEngine, true, func(ctx context.Context, ws world.WorldState) error {
		// Load the record this transaction will replace.
		stored, err := loadBuildRunRecord(ctx, ws, runID, expectedParentSpaceID, "")
		if err != nil {
			return err
		}

		// Apply the update to a copy, then store it.
		rec := stored.CloneVT()
		if !update(rec) {
			return nil
		}
		return writeBuildRunRecord(ctx, ws, rec)
	})
}

// loadBuildRunRecord reads the persisted BuildRunRecord for runID from childWS
// and enforces strict parent Space ownership (P0-1 cross-Space isolation).
func loadBuildRunRecord(
	ctx context.Context,
	childWS world.WorldState,
	runID string,
	expectedParentSpaceID string,
	expectedChildSpaceID string,
) (*BuildRunRecord, error) {
	// Require valid child WorldState, run ID, and owning parent Space ID.
	cleanRunID := strings.TrimSpace(runID)
	cleanParent := strings.TrimSpace(expectedParentSpaceID)
	if childWS == nil || cleanRunID == "" {
		return nil, ErrRunNotFound
	}
	if cleanParent == "" {
		return nil, errors.Wrap(ErrAccessDenied, "parent space id is required for reconnect")
	}

	// Look up the persisted run record in the disposable child Space World.
	obj, exists, err := childWS.GetObject(ctx, runRecordKey(cleanRunID))
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup run record %q", cleanRunID)
	}
	if !exists || obj == nil {
		return nil, errors.Wrapf(ErrRunNotFound, "run %q", cleanRunID)
	}

	// Unmarshal the BuildRunRecord block before releasing the deferred object handle.
	var rec *BuildRunRecord
	_, _, readErr := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		rec, uerr = block.UnmarshalBlock[BuildRunRecord](ctx, bcs)
		return uerr
	})
	if readErr != nil {
		return nil, errors.Wrapf(readErr, "unmarshal run record %q", cleanRunID)
	}

	// Fail closed on any cross-Space, mismatched run_id, or mismatched child_space_id access.
	if rec.GetParentSpaceId() == "" || rec.GetParentSpaceId() != cleanParent {
		return nil, errors.Wrapf(ErrAccessDenied, "run %q belongs to a different parent space", cleanRunID)
	}
	if rec.GetRunId() != cleanRunID {
		return nil, errors.Wrapf(ErrRunNotFound, "run record id %q does not match %q", rec.GetRunId(), cleanRunID)
	}
	if cleanChild := strings.TrimSpace(expectedChildSpaceID); cleanChild != "" && rec.GetChildSpaceId() != cleanChild {
		return nil, errors.Wrapf(ErrAccessDenied, "run %q child space %q does not match %q", cleanRunID, rec.GetChildSpaceId(), cleanChild)
	}
	return rec, nil
}

// persistBuildRunCanceled records cancellation at canceledAt inside childEngine's
// BuildRunRecord so post-disposal and post-restart reconnects observe CANCELED.
func persistBuildRunCanceled(
	ctx context.Context,
	childEngine world.Engine,
	runID string,
	expectedParentSpaceID string,
	reason string,
	canceledAt time.Time,
) error {
	if childEngine == nil {
		return nil
	}
	return updateBuildRunRecord(ctx, childEngine, runID, expectedParentSpaceID, func(rec *BuildRunRecord) bool {
		rec.Canceled = true
		rec.CancelReason = strings.TrimSpace(reason)
		rec.TransitionedAt = timestamp.New(canceledAt)
		return true
	})
}

// persistBuildRunHandoff records verified AssembleForBuildRun role output wire
// refs inside childEngine's BuildRunRecord so post-disposal and post-restart
// InspectArtifactTree and PromoteArtifact work identically.
func persistBuildRunHandoff(
	ctx context.Context,
	childEngine world.Engine,
	runID string,
	expectedParentSpaceID string,
	rawSnap *os_build.RunSnapshot,
	manifest *os_sources.HandoffManifest,
) error {
	// Skip when engine, snapshot, or manifest is absent.
	if childEngine == nil || rawSnap == nil || manifest == nil {
		return nil
	}

	// Serialize each resolved transform-complete role output BlockRef and verified
	// per-role UnixFS summary in sorted order.
	ts := rawSnap.Tasks[handoffStepName]
	if ts == nil || len(ts.OutputRefs) == 0 {
		return nil
	}
	names := make([]string, 0, len(ts.OutputRefs))
	for name := range ts.OutputRefs {
		names = append(names, name)
	}
	slices.Sort(names)
	refs := make([]*TaskOutputRef, 0, len(names))
	for _, name := range names {
		ref := ts.OutputRefs[name]
		if ref == nil || ref.GetEmpty() {
			continue
		}
		art := rawSnap.Artifacts[name]
		if art == nil || strings.TrimSpace(art.Digest) == "" {
			return errors.Wrapf(os_build.ErrOutputUnreadable, "missing verified UnixFS summary for handoff output %q", name)
		}
		refs = append(refs, &TaskOutputRef{
			Name:       name,
			RootRef:    ref.MarshalWireString(),
			EntryCount: clampUint32(art.EntryCount),
			TotalBytes: art.TotalBytes,
			Digest:     art.Digest,
		})
	}

	// Record the handoff in the child Space World.
	return updateBuildRunRecord(ctx, childEngine, runID, expectedParentSpaceID, func(rec *BuildRunRecord) bool {
		// Store the verified outputs over any earlier failure.
		rec.HandoffOutputs = refs
		rec.HandoffManifestDigest = manifest.ManifestDigest
		rec.HandoffCompleted = true
		rec.Failed = false
		rec.FailureReason = ""

		// Keep the time of a cancellation.
		if !rec.GetCanceled() {
			rec.TransitionedAt = nil
		}
		return true
	})
}

// persistBuildRunFailed records a terminal service-level failure at failedAt (such
// as system-sources handoff failure, graph audit mismatch, or interruption) inside
// childEngine's BuildRunRecord so post-restart reconnects fail closed (B2).
func persistBuildRunFailed(
	ctx context.Context,
	childEngine world.Engine,
	runID string,
	expectedParentSpaceID string,
	reason string,
	failedAt time.Time,
) error {
	if childEngine == nil {
		return nil
	}
	return updateBuildRunRecord(ctx, childEngine, runID, expectedParentSpaceID, func(rec *BuildRunRecord) bool {
		// A cancellation stays the run's outcome.
		if rec.GetCanceled() {
			return false
		}

		// Record the failure, its reason and its time.
		rec.Failed = true
		rec.FailureReason = strings.TrimSpace(reason)
		rec.TransitionedAt = timestamp.New(failedAt)
		return true
	})
}

// persistBuildRunWorkerLost records lostAt as the time this host found the run's
// worker lost and returns the recorded time. The first recorded transition wins,
// so every later reconnect reports the same time.
func persistBuildRunWorkerLost(
	ctx context.Context,
	childEngine world.Engine,
	runID string,
	expectedParentSpaceID string,
	lostAt time.Time,
) (time.Time, error) {
	var recorded time.Time
	err := updateBuildRunRecord(ctx, childEngine, runID, expectedParentSpaceID, func(rec *BuildRunRecord) bool {
		// Keep a transition that is already recorded.
		recorded = os_build.LatestTime(rec.GetTransitionedAt().AsTime())
		if !recorded.IsZero() {
			return false
		}

		// Record the loss time.
		recorded = lostAt
		rec.TransitionedAt = timestamp.New(lostAt)
		return true
	})
	if err != nil {
		return time.Time{}, err
	}
	return recorded, nil
}

// persistBuildRunGraphAuditVerified records that BUILD_MODE_GRAPH execution
// passed os_build.AuditGraphRun so post-restart reconnects verify audit status (B1).
func persistBuildRunGraphAuditVerified(
	ctx context.Context,
	childEngine world.Engine,
	runID string,
	expectedParentSpaceID string,
) error {
	if childEngine == nil {
		return nil
	}
	return updateBuildRunRecord(ctx, childEngine, runID, expectedParentSpaceID, func(rec *BuildRunRecord) bool {
		rec.GraphAuditVerified = true
		return true
	})
}

// applyPersistedRunRecordState overlays durable BuildRunRecord terminal and
// verification gates onto rawSnap so reconnected WatchBuildRun,
// InspectArtifactTree, and PromoteArtifact never misreport failed, canceled,
// unaudited, or interrupted SPACEWAVE_OS runs as SUCCEEDED (B1/B2/B4).
func applyPersistedRunRecordState(
	rawSnap *os_build.RunSnapshot,
	rec *BuildRunRecord,
	treatPendingAsInterrupted bool,
) {
	// Return early when either snapshot or persisted record is absent.
	if rawSnap == nil || rec == nil {
		return
	}
	if rec.GetCanceled() {
		reason := strings.TrimSpace(rec.GetCancelReason())
		if reason == "" {
			reason = "canceled"
		}
		rawSnap.Phase = os_build.PhaseCanceled
		rawSnap.TransitionedAt = os_build.LatestTime(rec.GetTransitionedAt().AsTime())
		rawSnap.OutputsVerified = false
		rawSnap.FailureReason = reason
		return
	}
	if rec.GetFailed() {
		reason := strings.TrimSpace(rec.GetFailureReason())
		if reason == "" {
			reason = "build failed"
		}
		rawSnap.Phase = os_build.PhaseFailed
		rawSnap.TransitionedAt = os_build.LatestTime(rec.GetTransitionedAt().AsTime())
		rawSnap.OutputsVerified = false
		rawSnap.FailureReason = reason
		return
	}
	if rawSnap.Phase != os_build.PhaseSucceeded {
		return
	}

	// Refuse to report SUCCEEDED when required graph audit or system-sources handoff has not completed.
	if rec.GetRequiresGraphAudit() && !rec.GetGraphAuditVerified() {
		rawSnap.OutputsVerified = false
		if treatPendingAsInterrupted {
			rawSnap.Phase = os_build.PhaseFailed
			rawSnap.FailureReason = "graph execution audit did not complete before restart"
		} else {
			rawSnap.Phase = os_build.PhaseRunning
		}
		return
	}
	if rec.GetRequiresSystemSourcesHandoff() && !rec.GetHandoffCompleted() {
		rawSnap.OutputsVerified = false
		if treatPendingAsInterrupted {
			rawSnap.Phase = os_build.PhaseFailed
			rawSnap.FailureReason = "system-sources handoff did not complete before restart"
		} else {
			rawSnap.Phase = os_build.PhaseRunning
		}
	}
}
