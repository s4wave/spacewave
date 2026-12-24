package os_build_service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_build "github.com/s4wave/spacewave/os/build"
	os_space "github.com/s4wave/spacewave/os/space"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

const (
	// buildOperationKeyPrefix namespaces persisted parent-World build operations.
	buildOperationKeyPrefix = "os/build/operation/"
)

// buildOperationKey returns the parent Space World key for opID.
func buildOperationKey(opID string) string {
	return buildOperationKeyPrefix + strings.TrimSpace(opID)
}

// isTerminalOperationPhase reports whether phase represents a final state.
func isTerminalOperationPhase(phase OperationPhase) bool {
	switch phase {
	case OperationPhase_OPERATION_PHASE_SUCCEEDED,
		OperationPhase_OPERATION_PHASE_FAILED,
		OperationPhase_OPERATION_PHASE_CANCELED,
		OperationPhase_OPERATION_PHASE_ACCESS_DENIED,
		OperationPhase_OPERATION_PHASE_WORKER_LOST,
		OperationPhase_OPERATION_PHASE_STALE:
		return true
	default:
		return false
	}
}

// runPhaseToOperationPhase maps a BuildRunSnapshot RunPhase to OperationPhase.
func runPhaseToOperationPhase(phase RunPhase) OperationPhase {
	switch phase {
	case RunPhase_RUN_PHASE_PLANNED:
		return OperationPhase_OPERATION_PHASE_PLANNED
	case RunPhase_RUN_PHASE_RUNNING:
		return OperationPhase_OPERATION_PHASE_RUNNING
	case RunPhase_RUN_PHASE_VERIFYING:
		return OperationPhase_OPERATION_PHASE_VERIFYING
	case RunPhase_RUN_PHASE_SUCCEEDED:
		return OperationPhase_OPERATION_PHASE_SUCCEEDED
	case RunPhase_RUN_PHASE_FAILED:
		return OperationPhase_OPERATION_PHASE_FAILED
	case RunPhase_RUN_PHASE_CANCELED:
		return OperationPhase_OPERATION_PHASE_CANCELED
	case RunPhase_RUN_PHASE_ACCESS_DENIED:
		return OperationPhase_OPERATION_PHASE_ACCESS_DENIED
	case RunPhase_RUN_PHASE_WORKER_LOST:
		return OperationPhase_OPERATION_PHASE_WORKER_LOST
	case RunPhase_RUN_PHASE_STALE:
		return OperationPhase_OPERATION_PHASE_STALE
	default:
		return OperationPhase_OPERATION_PHASE_UNKNOWN
	}
}

// operationPhaseToRunPhase maps a persisted OperationPhase to a RunPhase for discovery.
func operationPhaseToRunPhase(phase OperationPhase) RunPhase {
	switch phase {
	case OperationPhase_OPERATION_PHASE_PLANNED:
		return RunPhase_RUN_PHASE_PLANNED
	case OperationPhase_OPERATION_PHASE_SUBMITTING, OperationPhase_OPERATION_PHASE_RUNNING:
		return RunPhase_RUN_PHASE_RUNNING
	case OperationPhase_OPERATION_PHASE_VERIFYING:
		return RunPhase_RUN_PHASE_VERIFYING
	case OperationPhase_OPERATION_PHASE_SUCCEEDED:
		return RunPhase_RUN_PHASE_SUCCEEDED
	case OperationPhase_OPERATION_PHASE_FAILED:
		return RunPhase_RUN_PHASE_FAILED
	case OperationPhase_OPERATION_PHASE_CANCELED:
		return RunPhase_RUN_PHASE_CANCELED
	case OperationPhase_OPERATION_PHASE_ACCESS_DENIED:
		return RunPhase_RUN_PHASE_ACCESS_DENIED
	case OperationPhase_OPERATION_PHASE_WORKER_LOST:
		return RunPhase_RUN_PHASE_WORKER_LOST
	case OperationPhase_OPERATION_PHASE_STALE:
		return RunPhase_RUN_PHASE_STALE
	default:
		return RunPhase_RUN_PHASE_UNKNOWN
	}
}

// SubmitPlanBuild persists planning intent in the parent Space World before
// creating any child Space, deduplicates retries by idempotency_key, runs
// planning asynchronously on the service lifecycle context, and returns the
// operation key promptly.
func (s *Service) SubmitPlanBuild(
	ctx context.Context,
	req *SubmitPlanBuildRequest,
) (*SubmitPlanBuildResponse, error) {
	// Enforce Space caller binding, writer authority, and required plan parameters.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetPlan().GetWorkspaceKey()) == "" {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, "submit plan request workspace_key is required")
	}
	if s.parentEngine == nil || s.parentWS == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "parent world engine is required for persisted operations")
	}

	// Load the saved workspace and verify expected_workspace_revision if specified.
	planReq := req.GetPlan().CloneVT()
	wsKey, err := os_space.ValidateObjectKey(planReq.GetWorkspaceKey())
	if err != nil {
		return nil, err
	}
	ws, err := loadSavedWorkspace(ctx, s.parentWS, wsKey)
	if err != nil {
		return nil, err
	}
	wsRev := ws.GetDraftRevision()
	if exp := planReq.GetExpectedWorkspaceRevision(); exp != 0 && exp != wsRev {
		return nil, errors.Wrapf(os_build.ErrPlanStale, "workspace revision is %d, expected %d", wsRev, exp)
	}

	// Derive a deterministic operation ID when idempotency_key is provided so
	// concurrent or repeated presses return the exact same operation key.
	idemKey := strings.TrimSpace(req.GetIdempotencyKey())
	opID := ulid.NewULID()
	if idemKey != "" {
		opID = deriveOperationID(wsKey, wsRev, planReq.GetMode(), planReq.GetDeviceKey(), idemKey)
	}
	opKey := buildOperationKey(opID)

	// Serialize idempotent creation so duplicate requests never spawn two planners.
	s.opMu.Lock()
	if existing, found, lerr := loadBuildOperation(ctx, s.parentWS, opKey); lerr == nil && found && existing != nil {
		s.opMu.Unlock()
		return &SubmitPlanBuildResponse{
			OperationKey: opKey,
			Operation:    existing,
		}, nil
	}
	now := s.nowFn()
	op := &BuildOperation{
		OperationId:       opID,
		IdempotencyKey:    idemKey,
		ParentSpaceId:     s.parentSpaceID,
		WorkspaceKey:      wsKey,
		WorkspaceRevision: wsRev,
		Mode:              planReq.GetMode(),
		DeviceKey:         strings.TrimSpace(planReq.GetDeviceKey()),
		ClusterKey:        strings.TrimSpace(planReq.GetClusterKey()),
		Phase:             OperationPhase_OPERATION_PHASE_PLANNING,
		CreatedAt:         timestamp.New(now),
		UpdatedAt:         timestamp.New(now),
	}
	defaultHostRecoveryGate.registerActiveOp(s.parentSpaceID, opKey)
	if err := storeBuildOperation(ctx, s.parentEngine, op); err != nil {
		defaultHostRecoveryGate.unregisterActiveOp(s.parentSpaceID, opKey)
		s.opMu.Unlock()
		return nil, errors.Wrap(err, "persist build operation")
	}
	s.activeOps[opKey] = struct{}{}
	s.opMu.Unlock()

	// Run planning asynchronously on s.opCtx so client disconnect never cancels it.
	s.wg.Go(func() {
		s.executePlanOperation(opKey, op.CloneVT(), planReq)
	})
	return &SubmitPlanBuildResponse{
		OperationKey: opKey,
		Operation:    op.CloneVT(),
	}, nil
}

// executePlanOperation runs PlanBuild on s.opCtx and updates the persisted
// BuildOperation in parentEngine with either PLANNED or a clear failure/recovery.
func (s *Service) executePlanOperation(opKey string, op *BuildOperation, planReq *PlanBuildRequest) {
	// Execute PlanBuild on the service lifecycle context (surviving client disconnect).
	defer s.clearActiveOp(opKey)
	resp, err := s.planBuildAsWriter(s.opCtx, planReq)
	now := s.nowFn()
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if latest, found, lerr := loadBuildOperation(s.bgCtx, s.parentWS, opKey); lerr == nil && found && latest != nil {
		op = latest
	}

	// Persist terminal failure with recovery hint if planning did not succeed.
	if err != nil {
		op.Phase = OperationPhase_OPERATION_PHASE_FAILED
		if errors.Is(err, ErrDeviceNotApproved) || errors.Is(err, ErrWriteDenied) {
			op.Phase = OperationPhase_OPERATION_PHASE_ACCESS_DENIED
		}
		op.FailureReason = err.Error()
		op.RecoveryHint = "Fix the configuration or host status and press P to plan again."
		op.UpdatedAt = timestamp.New(now)
		_ = storeBuildOperation(s.bgCtx, s.parentEngine, op)
		return
	}

	// Persist PLANNED run identity and digests so any viewer can resume.
	snap := resp.GetSnapshot()
	op.Phase = OperationPhase_OPERATION_PHASE_PLANNED
	op.RunId = snap.GetRunId()
	op.ChildSpaceId = snap.GetChildSpaceId()
	op.JobKey = snap.GetJobKey()
	op.PlanDigest = snap.GetPlanDigest()
	op.InputDigest = snap.GetInputDigest()

	// Record worker placement, task count, and clear prior error state.
	op.WorkerKey = snap.GetWorkerKey()
	op.ClusterKey = snap.GetClusterKey()
	op.TotalTasks = uint32(len(snap.GetTasks())) //nolint:gosec // bounded step count
	op.FailureReason = ""
	op.RecoveryHint = ""
	op.UpdatedAt = timestamp.New(now)
	_ = storeBuildOperation(s.bgCtx, s.parentEngine, op)
}

// SubmitStartBuild transitions a PLANNED BuildOperation into RUNNING
// idempotently without duplicating Forge Jobs on repeated calls.
func (s *Service) SubmitStartBuild(
	ctx context.Context,
	req *SubmitStartBuildRequest,
) (*SubmitStartBuildResponse, error) {
	// Enforce Space caller binding and writer authority.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	if req == nil {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, "submit start request is nil")
	}
	if s.parentEngine == nil || s.parentWS == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "parent world engine is required")
	}

	// Resolve the persisted BuildOperation key by operation_key or run_id.
	opKey, _, err := s.resolveOperationForStart(ctx, req)
	if err != nil {
		return nil, err
	}

	// Serialize the PLANNED -> SUBMITTING claim so duplicate commands never submit twice.
	s.opMu.Lock()
	op, found, lerr := loadBuildOperation(ctx, s.parentWS, opKey)
	if lerr != nil {
		s.opMu.Unlock()
		return nil, lerr
	}
	if !found || op == nil {
		s.opMu.Unlock()
		return nil, errors.Wrapf(ErrRunNotFound, "operation %q not found", opKey)
	}
	if op.GetPhase() == OperationPhase_OPERATION_PHASE_PLANNING {
		s.opMu.Unlock()
		return nil, errors.New("plan is still in progress; wait for PLANNED before starting")
	}
	if op.GetPhase() != OperationPhase_OPERATION_PHASE_PLANNED {
		s.opMu.Unlock()
		return &SubmitStartBuildResponse{
			OperationKey: opKey,
			Operation:    op.CloneVT(),
		}, nil
	}

	// Verify plan digest freshness before claiming SUBMITTING.
	now := s.nowFn()
	if wantDigest := strings.TrimSpace(req.GetPlanDigest()); wantDigest != "" && wantDigest != op.GetPlanDigest() {
		op.Phase = OperationPhase_OPERATION_PHASE_STALE
		op.FailureReason = "plan digest mismatch; replan required"
		op.RecoveryHint = "Press P to create a fresh plan from the saved workspace."
		op.UpdatedAt = timestamp.New(now)
		_ = storeBuildOperation(ctx, s.parentEngine, op)
		s.opMu.Unlock()
		return &SubmitStartBuildResponse{OperationKey: opKey, Operation: op.CloneVT()}, nil
	}

	// Claim SUBMITTING atomically in parent World before launching async StartBuild.
	cmdID := strings.TrimSpace(req.GetCommandId())
	if cmdID == "" {
		cmdID = ulid.NewULID()
	}
	op.Phase = OperationPhase_OPERATION_PHASE_SUBMITTING
	op.StartCommandId = cmdID
	op.UpdatedAt = timestamp.New(now)
	defaultHostRecoveryGate.registerActiveOp(s.parentSpaceID, opKey)
	if err := storeBuildOperation(ctx, s.parentEngine, op); err != nil {
		defaultHostRecoveryGate.unregisterActiveOp(s.parentSpaceID, opKey)
		s.opMu.Unlock()
		return nil, errors.Wrap(err, "persist submitting operation state")
	}

	// Record opKey as active before releasing opMu so recovery cannot race it.
	opSnap := op.CloneVT()
	s.activeOps[opKey] = struct{}{}
	s.opMu.Unlock()

	// Run Forge submission on s.opCtx so client disconnect never aborts an accepted start.
	s.wg.Go(func() {
		s.executeStartOperation(opKey, opSnap, req.GetExpectedWorkspaceRevision())
	})
	return &SubmitStartBuildResponse{
		OperationKey: opKey,
		Operation:    opSnap.CloneVT(),
	}, nil
}

// executeStartOperation runs startBuildAsWriter on s.opCtx and persists the
// resulting RUNNING or terminal state onto the parent World BuildOperation.
func (s *Service) executeStartOperation(opKey string, op *BuildOperation, expectedWorkspaceRevision uint64) {
	// Submit the single Forge Job on the service lifecycle context (surviving client disconnect).
	defer s.clearActiveOp(opKey)
	startResp, err := s.startBuildAsWriter(s.opCtx, &StartBuildRequest{
		RunId:                     op.GetRunId(),
		PlanDigest:                op.GetPlanDigest(),
		ExpectedWorkspaceRevision: expectedWorkspaceRevision,
	})
	now := s.nowFn()
	s.opMu.Lock()
	if cur, ok, gerr := loadBuildOperation(s.bgCtx, s.parentWS, opKey); gerr == nil && ok && cur != nil {
		op = cur
	}

	// Persist terminal failure, staleness, denial, or cancellation if start did not succeed.
	if err != nil {
		op.Phase = OperationPhase_OPERATION_PHASE_FAILED
		op.RecoveryHint = "Review the error and press P to replan."
		switch {
		case errors.Is(err, os_build.ErrPlanStale) || errors.Is(err, ErrPlanStale):
			op.Phase = OperationPhase_OPERATION_PHASE_STALE
		case errors.Is(err, os_build.ErrBuildCanceled):
			op.Phase = OperationPhase_OPERATION_PHASE_CANCELED
			op.RecoveryHint = ""
		case errors.Is(err, ErrDeviceNotApproved) || errors.Is(err, ErrWriteDenied):
			op.Phase = OperationPhase_OPERATION_PHASE_ACCESS_DENIED
		}
		op.FailureReason = err.Error()
		op.UpdatedAt = timestamp.New(now)
		_ = storeBuildOperation(s.bgCtx, s.parentEngine, op)
		s.opMu.Unlock()
		return
	}

	// Persist RUNNING state (without regressing a terminal phase) and mirror live updates.
	if !isTerminalOperationPhase(op.GetPhase()) {
		applySnapshotToOperation(op, startResp.GetSnapshot(), now)
		_ = storeBuildOperation(s.bgCtx, s.parentEngine, op)
	}
	runID := op.GetRunId()
	s.opMu.Unlock()
	if run, ok := s.getRun(runID); ok {
		s.startMirrorRunToOperation(opKey, run)
	}
}

// markOperationCanceled updates a non-terminal persisted BuildOperation for
// runID to OPERATION_PHASE_CANCELED when CancelBuildRun stops an unstarted or
// reconnected run outside mirrorRunToOperation.
func (s *Service) markOperationCanceled(runID, reason string) {
	// Skip when parent World is unavailable or runID is empty.
	runID = strings.TrimSpace(runID)
	if s.parentEngine == nil || s.parentWS == nil || runID == "" {
		return
	}

	// Locate and update any non-terminal BuildOperation matching runID under opMu.
	s.opMu.Lock()
	defer s.opMu.Unlock()
	ops, err := listBuildOperations(s.bgCtx, s.parentWS, "")
	if err != nil {
		return
	}
	now := s.nowFn()
	for _, op := range ops {
		if op.GetRunId() != runID || isTerminalOperationPhase(op.GetPhase()) {
			continue
		}
		op.Phase = OperationPhase_OPERATION_PHASE_CANCELED
		op.FailureReason = reason
		op.RecoveryHint = ""
		op.UpdatedAt = timestamp.New(now)
		_ = storeBuildOperation(s.bgCtx, s.parentEngine, op)
	}
}

// WatchBuildOperation streams persisted BuildOperation updates from the parent
// Space World using WaitSeqno (zero polling) until terminal phase or cancel.
func (s *Service) WatchBuildOperation(
	req *WatchBuildOperationRequest,
	strm SRPCOSBuildService_WatchBuildOperationStream,
) error {
	// Enforce Space caller authorization and resolve the operation key.
	ctx := strm.Context()
	if err := s.requireCaller(ctx); err != nil {
		return err
	}
	if s.parentWS == nil {
		return errors.Wrap(ErrSubSpaceUnavailable, "parent world state is required")
	}
	opKey := strings.TrimSpace(req.GetOperationKey())
	if opKey == "" && strings.TrimSpace(req.GetOperationId()) != "" {
		opKey = buildOperationKey(req.GetOperationId())
	}
	if opKey == "" {
		return errors.Wrap(ErrRunNotFound, "operation_key or operation_id is required")
	}

	// Stream updates on each parent World revision without polling.
	var lastSent *BuildOperation
	for {
		seqno, err := s.parentWS.GetSeqno(ctx)
		if err != nil {
			return err
		}
		op, found, err := loadBuildOperation(ctx, s.parentWS, opKey)
		if err != nil {
			return err
		}
		if !found || op == nil {
			return errors.Wrapf(ErrRunNotFound, "operation %q not found", opKey)
		}
		if lastSent == nil || !op.EqualVT(lastSent) {
			if err := strm.Send(op); err != nil {
				return err
			}
			lastSent = op.CloneVT()
			if isTerminalOperationPhase(op.GetPhase()) {
				return nil
			}
		}
		if _, err := s.parentWS.WaitSeqno(ctx, seqno+1); err != nil {
			return err
		}
	}
}

// clearActiveOp removes opKey from the local and process-wide in-flight operation sets.
func (s *Service) clearActiveOp(opKey string) {
	s.opMu.Lock()
	delete(s.activeOps, opKey)
	s.opMu.Unlock()
	defaultHostRecoveryGate.unregisterActiveOp(s.parentSpaceID, opKey)
}

// startMirrorRunToOperation launches mirrorRunToOperation at most once per run.
func (s *Service) startMirrorRunToOperation(opKey string, run *managedRun) {
	if run == nil || !run.mirrorStarted.CompareAndSwap(false, true) {
		return
	}
	s.wg.Go(func() {
		s.mirrorRunToOperation(opKey, run)
	})
}

// syncOperationRunning updates any persisted PLANNED BuildOperation for run
// when unary StartBuild transitions the run into RUNNING, and attaches live
// mirroring so ListBuildRuns stays accurate across restarts.
func (s *Service) syncOperationRunning(run *managedRun, snap *BuildRunSnapshot) {
	// Skip when parent World is unavailable or run is nil.
	if s.parentEngine == nil || s.parentWS == nil || run == nil || snap == nil {
		return
	}

	// Update any non-terminal persisted BuildOperation for run.runID under opMu.
	s.opMu.Lock()
	ops, err := listBuildOperations(s.bgCtx, s.parentWS, "")
	if err != nil {
		s.opMu.Unlock()
		return
	}
	now := s.nowFn()
	var mirrorKey string
	for _, op := range ops {
		if op.GetRunId() != run.runID || isTerminalOperationPhase(op.GetPhase()) {
			continue
		}
		applySnapshotToOperation(op, snap, now)
		_ = storeBuildOperation(s.bgCtx, s.parentEngine, op)
		if mirrorKey == "" {
			mirrorKey = buildOperationKey(op.GetOperationId())
		}
	}
	s.opMu.Unlock()
	if mirrorKey != "" {
		s.startMirrorRunToOperation(mirrorKey, run)
	}
}

// isDeviceOwnedByHost reports whether deviceKey belongs to this Service's host
// peer ID, using cache to avoid repeated parent-World Device reads.
func (s *Service) isDeviceOwnedByHost(
	ctx context.Context,
	deviceKey string,
	cache map[string]string,
) bool {
	// Allow recovery in unit tests that omit a session peer ID.
	hostPeer := s.hostPeerID()
	if hostPeer == "" {
		return true
	}
	cleanKey := strings.TrimSpace(deviceKey)
	if cleanKey == "" || s.parentWS == nil {
		return false
	}

	// Look up the Device peer ID from cache or the parent Space World.
	if peerID, ok := cache[cleanKey]; ok {
		return peerID != "" && peerID == hostPeer
	}
	var devPeerID string
	obj, exists, err := s.parentWS.GetObject(ctx, cleanKey)
	defer world.ReleaseObjectState(obj)
	if err == nil && exists && obj != nil {
		_, _, _ = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			dev, uerr := s4wave_device.UnmarshalDevice(ctx, bcs)
			if uerr == nil && dev != nil {
				devPeerID = strings.TrimSpace(dev.GetPeerId())
			}
			return uerr
		})
	}
	cache[cleanKey] = devPeerID
	return devPeerID != "" && devPeerID == hostPeer
}

// reconcilePlannedOperationFromChild inspects op's child Space read-only to
// reconcile a persisted PLANNED BuildOperation whose child BuildRunRecord or
// Forge Job already canceled, failed, succeeded, or lost its worker.
func (s *Service) reconcilePlannedOperationFromChild(
	ctx context.Context,
	op *BuildOperation,
	now interface{ Unix() int64 },
) {
	// Require provisioner, run ID, and child Space ID before mounting read-only.
	runID := strings.TrimSpace(op.GetRunId())
	childID := strings.TrimSpace(op.GetChildSpaceId())
	if s.provisioner == nil || runID == "" || childID == "" {
		return
	}
	child, release, err := s.provisioner.OpenRunSpace(ctx, childID)
	if err != nil {
		return
	}
	defer release()
	rec, err := loadBuildRunRecord(ctx, child.WorldState, runID, s.parentSpaceID, childID)
	if err != nil {
		return
	}

	// Reconcile persisted child cancel or failure markers first.
	if rec.GetCanceled() {
		reason := strings.TrimSpace(rec.GetCancelReason())
		if reason == "" {
			reason = "canceled by user"
		}
		op.Phase = OperationPhase_OPERATION_PHASE_CANCELED
		op.OutputsVerified = false
		op.FailureReason = reason
		op.RecoveryHint = ""
		op.UpdatedAt = &timestamp.Timestamp{Seconds: now.Unix()}
		_ = storeBuildOperation(ctx, s.parentEngine, op)
		return
	}
	if rec.GetFailed() {
		reason := strings.TrimSpace(rec.GetFailureReason())
		if reason == "" {
			reason = "build failed"
		}
		op.Phase = OperationPhase_OPERATION_PHASE_FAILED
		op.OutputsVerified = false
		op.FailureReason = reason
		op.UpdatedAt = &timestamp.Timestamp{Seconds: now.Unix()}
		_ = storeBuildOperation(ctx, s.parentEngine, op)
		return
	}

	// Leave unstarted plans in PLANNED when no Forge Job exists in the child Space.
	plan := planFromRunRecord(rec)
	jobObj, exists, jerr := child.WorldState.GetObject(ctx, plan.JobKey)
	world.ReleaseObjectState(jobObj)
	if jerr != nil || !exists {
		return
	}

	// Project the child Space Forge Job state onto the parent BuildOperation.
	rawSnap, ierr := os_build.InspectRun(ctx, child.WorldState, plan)
	if ierr != nil || rawSnap == nil {
		return
	}
	applyPersistedRunRecordState(rawSnap, rec, true)
	switch rawSnap.Phase {
	case os_build.PhaseRunning, os_build.PhaseVerifying:
		op.Phase = OperationPhase_OPERATION_PHASE_WORKER_LOST
		op.OutputsVerified = false
		op.FailureReason = "host restarted while build was running; ephemeral run worker was lost"
		op.RecoveryHint = "Press P to plan a fresh build from the saved workspace."
		op.UpdatedAt = &timestamp.Timestamp{Seconds: now.Unix()}
		_ = storeBuildOperation(ctx, s.parentEngine, op)
	case os_build.PhaseSucceeded, os_build.PhaseFailed, os_build.PhaseCanceled:
		proj := runSnapshotToProto(plan, rawSnap, rec.GetDeviceKey(), rec.GetWorkerKey(), rec.GetClusterKey(), rec.GetPromoteTargets(), nil, s.nowFn())
		applySnapshotToOperation(op, proj, now)
		_ = storeBuildOperation(ctx, s.parentEngine, op)
	}
}

// RecoverPersistedOperations settles any BuildOperation owned by this host that
// was interrupted mid-PLANNING, mid-SUBMITTING, or mid-RUNNING/VERIFYING by a
// previous host crash, and reconciles stale PLANNED operations from their child
// Space records without interfering with active or foreign-host operations.
func (s *Service) RecoverPersistedOperations(ctx context.Context) error {
	// Skip when parent World is unavailable (for example read-only mounts).
	if s.parentEngine == nil || s.parentWS == nil {
		return nil
	}

	// Serialize recovery against concurrent SubmitPlanBuild and SubmitStartBuild calls.
	s.opMu.Lock()
	defer s.opMu.Unlock()
	ops, err := listBuildOperations(ctx, s.parentWS, "")
	if err != nil {
		return err
	}
	now := s.nowFn()
	devicePeerCache := make(map[string]string)
	for _, op := range ops {
		// Never touch in-flight operations, live in-process runs, or foreign-host ops.
		opKey := buildOperationKey(op.GetOperationId())
		if _, active := s.activeOps[opKey]; active || defaultHostRecoveryGate.isOpActive(s.parentSpaceID, opKey) {
			continue
		}
		if runID := strings.TrimSpace(op.GetRunId()); runID != "" {
			if _, live := s.getRun(runID); live || defaultHostRecoveryGate.isRunActive(s.parentSpaceID, runID) {
				continue
			}
		}
		if !s.isDeviceOwnedByHost(ctx, op.GetDeviceKey(), devicePeerCache) {
			continue
		}

		// Settle interrupted non-terminal phases and reconcile stale PLANNED ops.
		switch op.GetPhase() {
		case OperationPhase_OPERATION_PHASE_PLANNING:
			if strings.TrimSpace(op.GetChildSpaceId()) != "" {
				continue
			}
			op.Phase = OperationPhase_OPERATION_PHASE_FAILED
			op.FailureReason = "planning was interrupted by a host restart before the run space was created"
			op.RecoveryHint = "Press P to plan again."
			op.UpdatedAt = timestamp.New(now)
			_ = storeBuildOperation(ctx, s.parentEngine, op)
		case OperationPhase_OPERATION_PHASE_SUBMITTING:
			op.Phase = OperationPhase_OPERATION_PHASE_FAILED
			op.FailureReason = "submission was interrupted by a host restart before Forge accepted the job"
			op.RecoveryHint = "Press P to plan again."
			op.UpdatedAt = timestamp.New(now)
			_ = storeBuildOperation(ctx, s.parentEngine, op)
		case OperationPhase_OPERATION_PHASE_RUNNING, OperationPhase_OPERATION_PHASE_VERIFYING:
			op.Phase = OperationPhase_OPERATION_PHASE_WORKER_LOST
			op.OutputsVerified = false
			op.FailureReason = "host restarted while build was running; ephemeral run worker was lost"
			op.RecoveryHint = "Press P to plan a fresh build from the saved workspace."
			op.UpdatedAt = timestamp.New(now)
			_ = storeBuildOperation(ctx, s.parentEngine, op)
		case OperationPhase_OPERATION_PHASE_PLANNED:
			s.reconcilePlannedOperationFromChild(ctx, op, now)
		}
	}
	return nil
}

// mirrorRunToOperation watches run.bcast (zero polling) and persists phase and
// task progress updates onto the parent World BuildOperation until terminal.
func (s *Service) mirrorRunToOperation(opKey string, run *managedRun) {
	var lastPhase RunPhase
	var lastCompleted uint32
	for {
		var snap *BuildRunSnapshot
		var waitCh <-chan struct{}
		run.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			snap = run.latest.CloneVT()
			waitCh = getWaitCh()
		})
		if snap != nil {
			completed := countCompletedTasks(snap.GetTasks())
			if snap.GetPhase() != lastPhase || completed != lastCompleted {
				s.opMu.Lock()
				if op, found, err := loadBuildOperation(s.bgCtx, s.parentWS, opKey); err == nil && found && op != nil {
					applySnapshotToOperation(op, snap, s.nowFn())
					_ = storeBuildOperation(s.bgCtx, s.parentEngine, op)
				}
				s.opMu.Unlock()
				lastPhase = snap.GetPhase()
				lastCompleted = completed
			}
			if isTerminalPhase(snap.GetPhase()) {
				return
			}
		}
		select {
		case <-s.opCtx.Done():
			return
		case <-waitCh:
		}
	}
}

// resolveOperationForStart locates the persisted BuildOperation by operation_key or run_id.
func (s *Service) resolveOperationForStart(
	ctx context.Context,
	req *SubmitStartBuildRequest,
) (string, *BuildOperation, error) {
	// Direct lookup by operation_key when provided.
	if key := strings.TrimSpace(req.GetOperationKey()); key != "" {
		op, found, err := loadBuildOperation(ctx, s.parentWS, key)
		if err != nil {
			return "", nil, err
		}
		if !found || op == nil {
			return "", nil, errors.Wrapf(ErrRunNotFound, "operation %q not found", key)
		}
		return key, op, nil
	}
	runID := strings.TrimSpace(req.GetRunId())
	if runID == "" {
		return "", nil, errors.Wrap(ErrRunNotFound, "operation_key or run_id is required")
	}
	ops, err := listBuildOperations(ctx, s.parentWS, "")
	if err != nil {
		return "", nil, err
	}
	for _, op := range ops {
		if op.GetRunId() == runID {
			return buildOperationKey(op.GetOperationId()), op, nil
		}
	}

	// Synthesize a persisted BuildOperation for an in-memory run planned via PlanBuild.
	if run, ok := s.getRun(runID); ok {
		snap := run.snapshot()
		if snap != nil {
			s.opMu.Lock()
			defer s.opMu.Unlock()
			if retryOps, rerr := listBuildOperations(ctx, s.parentWS, ""); rerr == nil {
				for _, op := range retryOps {
					if op.GetRunId() == runID {
						return buildOperationKey(op.GetOperationId()), op, nil
					}
				}
			}
			opID := ulid.NewULID()
			now := s.nowFn()
			op := &BuildOperation{
				OperationId:       opID,
				ParentSpaceId:     s.parentSpaceID,
				WorkspaceKey:      snap.GetWorkspaceKey(),
				WorkspaceRevision: snap.GetWorkspaceRevision(),
				Mode:              snap.GetMode(),
				DeviceKey:         snap.GetDeviceKey(),
				WorkerKey:         snap.GetWorkerKey(),
				ClusterKey:        snap.GetClusterKey(),
				CreatedAt:         timestamp.New(now),
				UpdatedAt:         timestamp.New(now),
			}
			applySnapshotToOperation(op, snap, now)
			if serr := storeBuildOperation(ctx, s.parentEngine, op); serr != nil {
				return "", nil, errors.Wrap(serr, "persist build operation for planned run")
			}
			return buildOperationKey(opID), op, nil
		}
	}
	return "", nil, errors.Wrapf(ErrRunNotFound, "no persisted operation found for run %q", runID)
}

// applySnapshotToOperation projects BuildRunSnapshot counters and terminal state onto op.
func applySnapshotToOperation(op *BuildOperation, snap *BuildRunSnapshot, now interface{ Unix() int64 }) {
	// Copy run identity and digest fields from snap onto op.
	if op == nil || snap == nil {
		return
	}
	op.Phase = runPhaseToOperationPhase(snap.GetPhase())
	op.RunId = snap.GetRunId()
	op.ChildSpaceId = snap.GetChildSpaceId()
	op.JobKey = snap.GetJobKey()
	op.PlanDigest = snap.GetPlanDigest()
	op.InputDigest = snap.GetInputDigest()

	// Copy verification status, failure details, and primary manifest digest.
	op.OutputsVerified = snap.GetOutputsVerified()
	op.FailureReason = snap.GetFailureReason()
	if suc := snap.GetSucceeded(); suc != nil {
		op.PrimaryManifestDigest = suc.GetPrimaryManifestDigest()
	}

	// Count completed, running, and failed tasks for high-level progress bars.
	tasks := snap.GetTasks()
	var completed, running, failed uint32
	for _, t := range tasks {
		if t.GetComplete() {
			completed++
		} else if strings.Contains(strings.ToUpper(t.GetState()), "RUNNING") {
			running++
		}
		if t.GetFailed() {
			failed++
		}
	}
	op.TotalTasks = uint32(len(tasks)) //nolint:gosec // bounded task list
	op.CompletedTasks = completed
	op.RunningTasks = running
	op.FailedTasks = failed
	op.UpdatedAt = &timestamp.Timestamp{Seconds: now.Unix()}
}

// countCompletedTasks counts tasks with Complete=true in tasks.
func countCompletedTasks(tasks []*BuildTaskSnapshot) uint32 {
	var n uint32
	for _, t := range tasks {
		if t.GetComplete() {
			n++
		}
	}
	return n
}

// deriveOperationID computes a deterministic 26-char lowercase ID from the
// idempotency tuple so duplicate SubmitPlanBuild calls map to one World key.
func deriveOperationID(wsKey string, wsRev uint64, mode BuildMode, deviceKey, idemKey string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%d|%d|%s|%s", wsKey, wsRev, int32(mode), strings.TrimSpace(deviceKey), idemKey)
	return hex.EncodeToString(h.Sum(nil))[:26]
}

// storeBuildOperation writes op and its BuildOperationTypeID atomically in parentEngine.
func storeBuildOperation(ctx context.Context, parentEngine world.Engine, op *BuildOperation) error {
	if parentEngine == nil || op == nil || strings.TrimSpace(op.GetOperationId()) == "" {
		return errors.Wrap(os_build.ErrInvalidSpec, "parent engine and build operation are required")
	}
	key := buildOperationKey(op.GetOperationId())
	return world.ExecTransaction(ctx, parentEngine, true, func(txCtx context.Context, ws world.WorldState) error {
		// Create or update the BuildOperation root block and record its World TypeID.
		existing, exists, err := ws.GetObject(txCtx, key)
		world.ReleaseObjectState(existing)
		if err != nil {
			return err
		}
		if !exists {
			obj, _, cerr := world.CreateWorldObject(txCtx, ws, key, func(bcs *block.Cursor) error {
				bcs.SetBlock(op, true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if cerr != nil {
				return cerr
			}
		} else {
			_, _, aerr := world.AccessWorldObject(txCtx, ws, key, true, func(bcs *block.Cursor) error {
				bcs.ClearAllRefs()
				bcs.SetBlock(op, true)
				return nil
			})
			if aerr != nil {
				return aerr
			}
		}
		return world_types.SetObjectType(txCtx, ws, key, BuildOperationTypeID)
	})
}

// loadBuildOperation reads one BuildOperation from parentWS by key.
func loadBuildOperation(
	ctx context.Context,
	parentWS world.WorldState,
	key string,
) (*BuildOperation, bool, error) {
	// Look up the object handle in parentWS before reading its block.
	obj, exists, err := parentWS.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, false, err
	}
	if !exists || obj == nil {
		return nil, false, nil
	}

	// Unmarshal the persisted BuildOperation root block.
	var op *BuildOperation
	_, _, readErr := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		op, uerr = block.UnmarshalBlock[BuildOperation](ctx, bcs)
		return uerr
	})
	if readErr != nil {
		return nil, false, readErr
	}
	if op == nil {
		return nil, false, nil
	}
	return op, true, nil
}

// listBuildOperations reads persisted BuildOperation objects from parentWS,
// optionally filtered by workspaceKey and sorted newest first.
func listBuildOperations(
	ctx context.Context,
	parentWS world.WorldState,
	workspaceFilter string,
) ([]*BuildOperation, error) {
	// Query only objects typed BuildOperationTypeID (no full-World scan).
	if parentWS == nil {
		return nil, nil
	}
	keys, err := world_types.ListObjectsWithType(ctx, parentWS, BuildOperationTypeID)
	if err != nil {
		return nil, err
	}
	ops := make([]*BuildOperation, 0, len(keys))
	for _, k := range keys {
		op, found, lerr := loadBuildOperation(ctx, parentWS, k)
		if lerr != nil || !found || op == nil {
			continue
		}
		if workspaceFilter != "" && op.GetWorkspaceKey() != workspaceFilter {
			continue
		}
		ops = append(ops, op)
	}
	slices.SortFunc(ops, func(a, b *BuildOperation) int {
		at := a.GetUpdatedAt().GetSeconds()
		bt := b.GetUpdatedAt().GetSeconds()
		if at != bt {
			if at > bt {
				return -1
			}
			return 1
		}
		return strings.Compare(b.GetOperationId(), a.GetOperationId())
	})
	return ops, nil
}

// buildRunSnapshotFromOperation converts a persisted BuildOperation into a
// discovery BuildRunSnapshot so ListBuildRuns finds runs after daemon restarts.
func buildRunSnapshotFromOperation(op *BuildOperation) *BuildRunSnapshot {
	if op == nil || strings.TrimSpace(op.GetRunId()) == "" {
		return nil
	}
	return &BuildRunSnapshot{
		RunId:             op.GetRunId(),
		JobKey:            op.GetJobKey(),
		ChildSpaceId:      op.GetChildSpaceId(),
		WorkspaceKey:      op.GetWorkspaceKey(),
		WorkspaceRevision: op.GetWorkspaceRevision(),
		Mode:              op.GetMode(),
		PlanDigest:        op.GetPlanDigest(),
		InputDigest:       op.GetInputDigest(),
		Phase:             operationPhaseToRunPhase(op.GetPhase()),
		OutputsVerified:   op.GetOutputsVerified(),
		DeviceKey:         op.GetDeviceKey(),
		WorkerKey:         op.GetWorkerKey(),
		ClusterKey:        op.GetClusterKey(),
		FailureReason:     op.GetFailureReason(),
		UpdatedAt:         op.GetUpdatedAt(),
	}
}
