package os_build_service

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_space "github.com/s4wave/spacewave/os/space"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/sirupsen/logrus"
)

// maxRetainedRuns caps completed run snapshots kept in Service.runs so repeated
// PlanBuild calls cannot leak unbounded in-memory metadata.
const maxRetainedRuns = 64

// managedRun tracks one Space-scoped OS build run from PlanBuild through
// terminal verification and optional promotion.
type managedRun struct {
	runID           string
	plan            *os_build.Plan
	planReq         *PlanBuildRequest
	workspace       *os_workspace.SkiffOSWorkspace
	device          *os_space.ApprovedDevice
	clusterKey      string
	runner          *os_build.Runner
	graph           *os_build_showinfo.PackageGraph
	promoteTargets  []string
	promotedTargets map[string]struct{}

	bcast           broadcast.Broadcast
	runSpace        *IsolatedRunSpace
	started         bool
	cancelRequested bool
	cancelReason    string
	canceledAt      time.Time
	latest          *BuildRunSnapshot
	rawSnap         *os_build.RunSnapshot
	handoffManifest *os_sources.HandoffManifest
	watchCancel     context.CancelFunc
	mirrorStarted   atomic.Bool
	unregActiveRun  func()
}

// Service implements SRPCOSBuildServiceServer for one mounted Space.
type Service struct {
	le                        *logrus.Entry
	parentSpaceID             string
	parentEngineID            string
	parentEngine              world.Engine
	parentWS                  world.WorldState
	authorizer                os_space.Authorizer
	provisioner               SubSpaceProvisioner
	consent                   forge_sandbox.PolicyConsent
	showInfoEval              ShowInfoEvaluator
	downloadFetcher           DownloadFetcher
	defaultEnvDigest          string
	defaultResolver           string
	defaultCluster            string
	entrypoints               buildEntrypoints
	toolRoot                  *os_build.ToolRoot
	toolRootVerifier          *os_build.ToolRootVerifier
	sourcesToolRoot           *forge_sandbox.SandboxRoot
	sourcesToolRootGuard      *os_sources.TrustedToolRootGuard
	sourcesVerifier           os_sources.TrustVerifier
	sourcesRegistry           *os_sources.Registry
	sourcesSandboxRunner      os_sources.SandboxExecutor
	sourcesStageMode          os_sources.StageMode
	sourcesBoardRoleOutputsFn func(ctx context.Context, rawSnap *os_build.RunSnapshot, profile *os_sources.TargetProfile) ([]*os_sources.StagedOutput, error)
	nowFn                     func() time.Time
	newRunIDFn                func() string

	mu                sync.RWMutex
	opMu              sync.Mutex
	runs              map[string]*managedRun
	activeOps         map[string]struct{}
	verifiedCache     map[string]verifiedPackageCacheEntry
	browseCache       map[string]*cachedBrowseSpace
	browseCacheClosed bool
	bgCtx             context.Context
	bgCancel          context.CancelFunc
	opCtx             context.Context
	opCancel          context.CancelFunc
	wg                sync.WaitGroup
}

// NewService constructs a Space-scoped OSBuildService.
func NewService(opts Options) *Service {
	// Fill logger, clock, and run ID generator defaults.
	le := opts.Logger
	if le == nil {
		le = logrus.NewEntry(logrus.New())
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	newRunIDFn := opts.NewRunID
	if newRunIDFn == nil {
		newRunIDFn = ulid.NewULID
	}

	// Fill default cluster key and Bubblewrap show-info evaluator.
	clusterKey := strings.TrimSpace(opts.DefaultClusterKey)
	if clusterKey == "" {
		clusterKey = defaultClusterKey
	}
	showInfoEval := opts.ShowInfoEvaluator
	if showInfoEval == nil && opts.SandboxRuntime != nil {
		showInfoEval = NewSandboxShowInfoEvaluator(opts.SandboxRuntime, opts.Consent, nil)
	}

	// Construct the service with its background and async operation lifecycle contexts.
	bgCtx, bgCancel := context.WithCancel(context.Background())
	opCtx, opCancel := context.WithCancel(bgCtx)
	return &Service{
		le:               le,
		parentSpaceID:    strings.TrimSpace(opts.ParentSpaceID),
		parentEngineID:   strings.TrimSpace(opts.ParentEngineID),
		parentEngine:     opts.ParentEngine,
		parentWS:         opts.ParentWorldState,
		authorizer:       opts.Authorizer,
		provisioner:      opts.Provisioner,
		consent:          opts.Consent,
		showInfoEval:     showInfoEval,
		downloadFetcher:  opts.DownloadFetcher,
		defaultEnvDigest: strings.TrimSpace(opts.DefaultBuildEnvDigest),
		defaultResolver:  strings.TrimSpace(opts.DefaultResolverVersion),
		defaultCluster:   clusterKey,
		entrypoints: buildEntrypoints{
			solve:    slices.Clone(opts.SolveEntrypoint),
			compile:  slices.Clone(opts.CompileEntrypoint),
			assemble: slices.Clone(opts.AssembleEntrypoint),
			pkg:      slices.Clone(opts.PackageEntrypoint),
		},
		toolRoot:                  opts.ToolRoot,
		toolRootVerifier:          os_build.NewToolRootVerifier(),
		sourcesToolRoot:           opts.SourcesToolRoot,
		sourcesToolRootGuard:      opts.SourcesToolRootGuard,
		sourcesVerifier:           opts.SourcesVerifier,
		sourcesRegistry:           opts.SourcesRegistry,
		sourcesSandboxRunner:      opts.SourcesSandboxRunner,
		sourcesStageMode:          opts.SourcesStageMode,
		sourcesBoardRoleOutputsFn: opts.SourcesBoardRoleOutputsFn,
		nowFn:                     nowFn,
		newRunIDFn:                newRunIDFn,
		runs:                      make(map[string]*managedRun),
		activeOps:                 make(map[string]struct{}),
		verifiedCache:             make(map[string]verifiedPackageCacheEntry),
		browseCache:               make(map[string]*cachedBrowseSpace),
		bgCtx:                     bgCtx,
		bgCancel:                  bgCancel,
		opCtx:                     opCtx,
		opCancel:                  opCancel,
	}
}

// Close cancels async operation workers and active run watchers, drains mounted
// disposable sub-Spaces while their WorldEngines are still live, and then
// cancels the service lifecycle context.
func (s *Service) Close() {
	// Stop async operation goroutines and snapshot active runs before releasing mounts.
	s.opCancel()
	s.mu.Lock()
	runs := make([]*managedRun, 0, len(s.runs))
	for _, r := range s.runs {
		runs = append(runs, r)
	}
	s.mu.Unlock()
	for _, r := range runs {
		r.cancelWatch()
	}
	s.wg.Wait()

	// Drain child Workers and release mounted sub-Spaces while child WorldEngines remain live.
	for _, r := range runs {
		r.releaseRunSpace()
	}
	s.closeBrowseCache()
	s.bgCancel()
}

// PlanBuild validates caller/writer authority, pinned workspace inputs, and an
// approved bwrap Device, provisions an isolated disposable run sub-Space,
// evaluates make show-info when in graph mode, and freezes an immutable Plan.
func (s *Service) PlanBuild(ctx context.Context, req *PlanBuildRequest) (*PlanBuildResponse, error) {
	// Enforce Space caller binding and writer authority before touching any state.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	return s.planBuildAsWriter(ctx, req)
}

// planBuildAsWriter executes PlanBuild after writer authority has already been verified.
func (s *Service) planBuildAsWriter(ctx context.Context, req *PlanBuildRequest) (*PlanBuildResponse, error) {
	// Validate request and provisioner availability.
	if req == nil {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, "plan request is nil")
	}
	if s.provisioner == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "sub-space provisioner is not configured")
	}

	// Validate explicit promotion target keys so no host path can ever be pre-authorized.
	promoteTargets, promoteSet, err := validatePromoteTargets(req.GetPromoteTargets())
	if err != nil {
		return nil, err
	}

	// Validate the approved Space Device, Forge Worker bwrap backend, and local policy consent.
	approvedDev, err := os_space.ValidateApprovedDevice(ctx, s.parentWS, req.GetDeviceKey(), s.consent, s.parentSpaceID, s.hostPeerID())
	if err != nil {
		return nil, err
	}

	// Resolve and verify the saved workspace and every pinned Space World source.
	resolved, err := ResolvePinnedWorkspace(
		ctx,
		s.parentWS,
		s.parentSpaceID,
		req,
		s.toolRoot,
		s.defaultEnvDigest,
		s.defaultResolver,
		s.entrypoints,
	)
	if err != nil {
		return nil, err
	}
	applyApprovedDeviceResources(resolved.Spec, approvedDev)

	// Provision an isolated disposable run sub-Space via real Spacewave APIs.
	runID := s.newRunIDFn()
	clusterKey := strings.TrimSpace(req.GetClusterKey())
	if clusterKey == "" {
		clusterKey = s.defaultCluster
	}
	runSpace, err := s.provisioner.CreateRunSpace(ctx, CreateRunSpaceRequest{
		LifecycleCtx:   s.bgCtx,
		RunID:          runID,
		ParentSpaceID:  s.parentSpaceID,
		ClusterKey:     clusterKey,
		Device:         approvedDev,
		ReadInputs:     resolved.ReadInputKeys,
		PromoteTargets: promoteSet,
		Sender:         s.authorizer.WriterPeerID(),
	})
	if err != nil {
		return nil, err
	}
	cleanupRunSpace := true
	defer func() {
		if cleanupRunSpace && runSpace.Release != nil {
			runSpace.Release()
		}
	}()

	// Materialize verified pinned inputs strictly inside the disposable child Space.
	ts := s.nowFn()
	materialized, err := MaterializeResolvedInputs(ctx, s.parentWS, runSpace.Child, resolved, ts)
	if err != nil {
		return nil, err
	}

	// Synthesize the frozen Plan via os/build (including real make show-info for graph mode).
	plan, pkgGraph, err := s.buildFrozenPlan(ctx, req, resolved, runID, runSpace, materialized)
	if err != nil {
		return nil, err
	}

	// Persist BuildRunRecord inside the disposable child Space World for crash-safe reconnect.
	rec := buildRunRecord(
		plan,
		s.parentSpaceID,
		approvedDev.DeviceKey,
		approvedDev.WorkerKey,
		runSpace.ClusterKey,
		promoteTargets,
		needsSystemSourcesAssembly(resolved.Workspace),
		ts,
	)
	if err := storeBuildRunRecord(ctx, runSpace.Child.Engine, rec); err != nil {
		return nil, errors.Wrap(err, "persist child space build run record")
	}

	// Construct the Forge Runner pinned to the approved Device and child Worker.
	peerID := strings.TrimSpace(runSpace.WorkerPeerID)
	if peerID == "" {
		peerID = approvedDev.DevicePeerID
	}
	placement := &forge_worker.Placement{
		WorkerObjectKey: approvedDev.WorkerKey,
		PeerId:          peerID,
	}
	runner, err := os_build.NewRunner(s.le, runSpace.Child, runSpace.ClusterKey, placement, runSpace.WorkerLostCh)
	if err != nil {
		return nil, err
	}

	// Publish the frozen RUN_PHASE_PLANNED snapshot and register the run in memory.
	initSnap := runSnapshotToProto(
		plan,
		&os_build.RunSnapshot{
			RunID:             plan.RunID,
			JobKey:            plan.JobKey,
			ChildSpaceID:      plan.ChildSpaceID,
			PlanDigest:        plan.PlanDigest,
			WorkspaceRevision: plan.WorkspaceRevision,
			Phase:             os_build.PhasePlanned,
		},
		approvedDev.DeviceKey,
		approvedDev.WorkerKey,
		runSpace.ClusterKey,
		promoteTargets,
		nil,
		ts,
	)

	// Track live in-process run ownership until releaseRunSpace tears down the worker.
	defaultHostRecoveryGate.registerActiveRun(s.parentSpaceID, runID)
	var unregOnce sync.Once
	run := &managedRun{
		runID:           runID,
		plan:            plan,
		planReq:         req.CloneVT(),
		workspace:       resolved.Workspace.CloneVT(),
		device:          approvedDev,
		clusterKey:      runSpace.ClusterKey,
		runSpace:        runSpace,
		runner:          runner,
		graph:           pkgGraph,
		promoteTargets:  promoteTargets,
		promotedTargets: make(map[string]struct{}),
		latest:          initSnap,
		unregActiveRun: func() {
			unregOnce.Do(func() {
				defaultHostRecoveryGate.unregisterActiveRun(s.parentSpaceID, runID)
			})
		},
	}

	// Register run in s.runs and prune oldest completed snapshots.
	s.mu.Lock()
	s.runs[runID] = run
	s.pruneCompletedRunsLocked()
	s.mu.Unlock()
	cleanupRunSpace = false
	return &PlanBuildResponse{Snapshot: initSnap.CloneVT()}, nil
}

// StartBuild re-verifies writer authority, plan digest, workspace revision,
// pinned inputs, and approved Device consent, submits real Forge Sandbox Tasks
// into the isolated sub-Space, and returns RUN_PHASE_RUNNING.
func (s *Service) StartBuild(ctx context.Context, req *StartBuildRequest) (*StartBuildResponse, error) {
	// Enforce Space caller binding and writer authority before starting the build.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	return s.startBuildAsWriter(ctx, req)
}

// startBuildAsWriter executes StartBuild after writer authority has already been verified.
func (s *Service) startBuildAsWriter(ctx context.Context, req *StartBuildRequest) (*StartBuildResponse, error) {
	// Validate required request fields and locate the planned run in memory.
	if req == nil || strings.TrimSpace(req.GetRunId()) == "" {
		return nil, errors.Wrap(ErrRunNotFound, "run_id is required")
	}
	run, ok := s.getRun(req.GetRunId())
	if !ok {
		return nil, errors.Wrapf(ErrRunNotFound, "run %q", req.GetRunId())
	}

	// Require exact PlanDigest match and atomically claim the single start slot.
	if strings.TrimSpace(req.GetPlanDigest()) == "" || req.GetPlanDigest() != run.plan.PlanDigest {
		return nil, errors.Wrapf(
			ErrPlanDigestMismatch,
			"got %q, want %q",
			req.GetPlanDigest(),
			run.plan.PlanDigest,
		)
	}
	if err := run.claimStart(); err != nil {
		return nil, err
	}

	// Re-validate the approved Device and local sandbox consent before running.
	if _, err := os_space.ValidateApprovedDevice(ctx, s.parentWS, run.device.DeviceKey, s.consent, s.parentSpaceID, s.hostPeerID()); err != nil {
		deniedAt := s.nowFn()
		s.persistRunFailure(run, err.Error(), deniedAt)
		s.publishDenied(run, err.Error(), "device_or_consent", deniedAt)
		run.releaseRunSpace()
		return nil, err
	}

	// Re-resolve the saved workspace and fail closed on any revision, pin, or non-stale error (B4).
	current, err := s.checkFreshnessBeforeStart(ctx, run, req.GetExpectedWorkspaceRevision())
	if err != nil {
		if canceled, reason := run.checkCancelRequested(); canceled && !errors.Is(err, ErrPlanStale) {
			s.finalizePreStartCancel(ctx, run, reason)
			return nil, errors.Wrap(os_build.ErrBuildCanceled, reason)
		}
		failedAt := s.nowFn()
		if !errors.Is(err, ErrPlanStale) {
			s.publishFailed(run, err.Error(), nil, failedAt)
		}
		s.persistRunFailure(run, err.Error(), failedAt)
		run.releaseRunSpace()
		return nil, err
	}

	// Honor any CancelBuildRun that arrived after claimStart before Forge submission.
	if canceled, reason := run.checkCancelRequested(); canceled {
		s.finalizePreStartCancel(ctx, run, reason)
		return nil, errors.Wrap(os_build.ErrBuildCanceled, reason)
	}

	// Submit the frozen Plan to Forge inside the isolated child Space.
	ts := s.nowFn()
	submitSnap, err := run.runner.Submit(ctx, run.plan, current.Workspace.GetDraftRevision(), current.InputDigest, ts)
	if err != nil {
		if canceled, reason := run.checkCancelRequested(); canceled {
			s.finalizePreStartCancel(ctx, run, reason)
			return nil, errors.Wrap(os_build.ErrBuildCanceled, reason)
		}
		failedAt := s.nowFn()
		if submitSnap == nil || !isTerminalRawPhase(submitSnap.Phase) {
			s.publishFailed(run, err.Error(), nil, failedAt)
		} else {
			submitSnap.TransitionedAt = failedAt
			proj := runSnapshotToProto(run.plan, submitSnap, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), ts)
			run.publish(proj, submitSnap)
		}
		s.persistRunFailure(run, err.Error(), failedAt)
		run.releaseRunSpace()
		return nil, err
	}
	if submitSnap.Phase == os_build.PhaseSucceeded {
		failedAt := s.nowFn()
		s.publishFailed(run, "submission cannot report terminal success", nil, failedAt)
		s.persistRunFailure(run, "submission cannot report terminal success", failedAt)
		run.releaseRunSpace()
		return nil, errors.Wrap(os_build.ErrBuildFailed, "submission cannot report terminal success")
	}

	// Atomically transition PLANNED -> RUNNING unless CancelBuildRun arrived mid-Submit (P1-2/B4).
	runningProto := runSnapshotToProto(run.plan, submitSnap, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), ts)
	if canceled, reason := run.publishRunningUnlessCanceled(runningProto, submitSnap); canceled {
		drainedSnap, cerr := run.runner.Cancel(ctx, run.plan, reason)
		if cerr != nil && !errors.Is(cerr, os_build.ErrBuildCanceled) {
			drainedSnap = nil
		}
		s.finalizeActiveCancel(run, drainedSnap, reason)
		return nil, errors.Wrap(os_build.ErrBuildCanceled, reason)
	}
	s.startRunMonitor(run)
	s.syncOperationRunning(run, runningProto)
	return &StartBuildResponse{Snapshot: runningProto.CloneVT()}, nil
}

// WatchBuildRun streams live and terminal BuildRunSnapshot updates using
// broadcast.Broadcast and World revision watches without polling.
func (s *Service) WatchBuildRun(
	req *WatchBuildRunRequest,
	strm SRPCOSBuildService_WatchBuildRunStream,
) error {
	// Enforce Space caller authorization and validate run identity.
	ctx := strm.Context()
	if err := s.requireCaller(ctx); err != nil {
		return err
	}
	if req == nil || strings.TrimSpace(req.GetRunId()) == "" {
		return errors.Wrap(ErrRunNotFound, "run_id is required")
	}

	// Reconnect directly from the disposable child Space World if not in memory.
	run, ok := s.getRun(req.GetRunId())
	if !ok {
		return s.watchReconnectedRun(ctx, req, strm)
	}
	if wantJob := strings.TrimSpace(req.GetJobKey()); wantJob != "" && wantJob != run.plan.JobKey {
		return errors.Wrapf(ErrRunNotFound, "job_key %q does not match run %q", wantJob, run.runID)
	}

	// Stream initial snapshot and every subsequent broadcast until terminal or cancel.
	var lastSent *BuildRunSnapshot
	for {
		var snap *BuildRunSnapshot
		var waitCh <-chan struct{}
		run.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			snap = run.latest.CloneVT()
			waitCh = getWaitCh()
		})
		if snap != nil && (lastSent == nil || !snap.EqualVT(lastSent)) {
			if err := strm.Send(snap); err != nil {
				return err
			}
			lastSent = snap
			if isTerminalPhase(snap.GetPhase()) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// CancelBuildRun enforces writer authority, cancels an unstarted or active build
// run (including post-restart reconnect via child_space_id), drains Forge Tasks,
// releases the child Worker mount while preserving outputs, and broadcasts CANCELED.
func (s *Service) CancelBuildRun(ctx context.Context, req *CancelBuildRunRequest) (*CancelBuildRunResponse, error) {
	// Enforce Space caller binding and writer authority.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetRunId()) == "" {
		return nil, errors.Wrap(ErrRunNotFound, "run_id is required")
	}
	cancelReason := strings.TrimSpace(req.GetReason())
	if cancelReason == "" {
		cancelReason = "canceled by user"
	}

	// Reconnect directly via child_space_id when run_id is not in memory (post-restart P1-7).
	run, ok := s.getRun(req.GetRunId())
	if !ok {
		return s.cancelReconnectedRun(ctx, req.GetRunId(), req.GetChildSpaceId(), cancelReason)
	}

	// Atomically claim PLANNED -> CANCELED or record cancelRequested if StartBuild is mid-flight (P1-2).
	ts := s.nowFn()
	canceledRaw := &os_build.RunSnapshot{
		RunID:             run.plan.RunID,
		JobKey:            run.plan.JobKey,
		ChildSpaceID:      run.plan.ChildSpaceID,
		PlanDigest:        run.plan.PlanDigest,
		WorkspaceRevision: run.plan.WorkspaceRevision,
		Phase:             os_build.PhaseCanceled,
		FailureReason:     cancelReason,
		TransitionedAt:    ts,
	}
	canceledProto := runSnapshotToProto(run.plan, canceledRaw, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), ts)
	outcome, cur := run.requestCancelAtomic(canceledProto, canceledRaw, cancelReason)
	switch outcome {
	case cancelClaimedPlanned:
		if rs := run.getRunSpace(); rs != nil && rs.Child != nil {
			_ = persistBuildRunCanceled(ctx, rs.Child.Engine, run.runID, s.parentSpaceID, cancelReason, ts)
		}
		run.releaseRunSpace()
		s.markOperationCanceled(run.runID, cancelReason)
		return &CancelBuildRunResponse{Snapshot: canceledProto.CloneVT()}, nil
	case cancelAlreadyTerminal:
		return &CancelBuildRunResponse{Snapshot: cur}, nil
	case cancelPendingSubmit:
		// Wait on run.bcast (zero polling) until StartBuild exits PLANNED and honors cancelRequested.
		settled, werr := run.waitForExitPlanned(ctx)
		if werr != nil {
			return nil, werr
		}
		return &CancelBuildRunResponse{Snapshot: settled}, nil
	}

	// Cancel monitorRunLoop and any in-flight system-sources assembly immediately before draining Forge Tasks (B4).
	run.cancelWatch()
	rs := run.getRunSpace()
	if rs == nil {
		if settled := run.snapshot(); isTerminalPhase(settled.GetPhase()) {
			return &CancelBuildRunResponse{Snapshot: settled}, nil
		}
		return s.cancelReconnectedRun(ctx, run.runID, run.plan.ChildSpaceID, cancelReason)
	}
	rawSnap, err := run.runner.Cancel(ctx, run.plan, cancelReason)
	if err != nil && !errors.Is(err, os_build.ErrBuildCanceled) {
		if settled := run.snapshot(); isTerminalPhase(settled.GetPhase()) {
			return &CancelBuildRunResponse{Snapshot: settled}, nil
		}
		return nil, err
	}

	// Never publish PhaseSucceeded from CancelBuildRun (for example when canceled during sources assembly).
	settled := s.finalizeActiveCancel(run, rawSnap, cancelReason)
	return &CancelBuildRunResponse{Snapshot: settled}, nil
}

// InspectArtifactTree reads and hashes every file in a run's UnixFS output tree
// inside its isolated child Space.
func (s *Service) InspectArtifactTree(
	ctx context.Context,
	req *InspectArtifactTreeRequest,
) (*InspectArtifactTreeResponse, error) {
	// Enforce Space caller authorization and validate run identity.
	if err := s.requireCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetRunId()) == "" {
		return nil, errors.Wrap(ErrRunNotFound, "run_id is required")
	}

	// Resolve the run's child WorldState, Plan, and persisted BuildRunRecord with P0-1 parent check.
	childWS, plan, rec, release, err := s.resolveChildWorldAndPlan(ctx, req.GetRunId(), req.GetChildSpaceId())
	if err != nil {
		return nil, err
	}
	defer release()

	// Prefer the verified in-memory snapshot when present, else inspect childWS and restore handoff outputs.
	var rawSnap *os_build.RunSnapshot
	if run, ok := s.getRun(req.GetRunId()); ok {
		rawSnap = run.rawSnapshot()
	}
	if rawSnap == nil {
		rawSnap, err = os_build.InspectRun(ctx, childWS, plan)
		if err != nil {
			return nil, err
		}
		applyPersistedRunRecordState(rawSnap, rec, true)
		if attachErr := attachPersistedHandoffOutputs(ctx, childWS, rawSnap, rec); attachErr != nil {
			return nil, attachErr
		}
	}
	treeName := strings.TrimSpace(req.GetArtifactName())
	if treeName == "" {
		treeName = plan.PrimaryOutputTree
	}
	ref, err := findTaskOutputRef(rawSnap, plan, strings.TrimSpace(req.GetStepName()), treeName)
	if err != nil {
		return nil, err
	}

	// Stream and hash every file and symlink in the UnixFS output tree.
	var manifest *os_build.TreeManifest
	if strings.HasPrefix(treeName, handoffRoleArtifactPrefix) {
		manifest, err = os_build.InspectHandoffTree(ctx, childWS, treeName, ref)
	} else {
		manifest, err = os_build.InspectUnixFSTree(ctx, childWS, treeName, ref)
	}
	if err != nil {
		return nil, err
	}
	return &InspectArtifactTreeResponse{
		Manifest: manifestToProto(manifest),
		Verified: rawSnap.Phase == os_build.PhaseSucceeded && rawSnap.OutputsVerified,
	}, nil
}

// PromoteArtifact copies a verified immutable output tree from the disposable
// run sub-Space into an explicitly pre-authorized parent Space object key.
func (s *Service) PromoteArtifact(
	ctx context.Context,
	req *PromoteArtifactRequest,
) (*PromoteArtifactResponse, error) {
	// Enforce Space caller binding, writer authority, and clean parent target key.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetRunId()) == "" {
		return nil, errors.Wrap(ErrRunNotFound, "run_id is required")
	}
	targetKey, err := os_space.ValidateObjectKey(req.GetTargetObjectKey())
	if err != nil {
		return nil, err
	}
	if s.parentEngine == nil {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, "parent world engine is required for promotion")
	}

	// Resolve run metadata from memory or post-restart reconnect (P1-7) with strict P0-1 parent check.
	run, inMemory := s.getRun(req.GetRunId())
	childSpaceID := strings.TrimSpace(req.GetChildSpaceId())
	if inMemory && childSpaceID == "" {
		childSpaceID = run.plan.ChildSpaceID
	}
	if !inMemory && childSpaceID == "" {
		return nil, errors.Wrapf(ErrRunNotFound, "run %q", req.GetRunId())
	}

	// Open the preserved child Space (read-only mount) and verify BuildRunRecord ownership + promote grants.
	if s.provisioner == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "sub-space provisioner is not configured")
	}
	child, release, err := s.provisioner.OpenRunSpace(ctx, childSpaceID)
	if err != nil {
		return nil, err
	}
	defer release()
	rec, err := loadBuildRunRecord(ctx, child.WorldState, req.GetRunId(), s.parentSpaceID, childSpaceID)
	if err != nil {
		return nil, err
	}

	// Reconstruct the fail-closed promotion ChildSpace enforcing persisted rec.PromoteTargets.
	plan := planFromRunRecord(rec)
	if inMemory {
		plan = run.plan
	}
	promoteSet := make(map[string]struct{}, len(rec.GetPromoteTargets()))
	for _, tgt := range rec.GetPromoteTargets() {
		if clean, verr := os_space.ValidateObjectKey(tgt); verr == nil {
			promoteSet[clean] = struct{}{}
		}
	}
	promotePolicy := buildRunChildPolicy(rec.GetChildSpaceId(), s.parentSpaceID, nil, promoteSet)
	promoteChild, err := os_build.NewChildSpace(promotePolicy, child.Engine, child.WorldState, s.authorizer.WriterPeerID())
	if err != nil {
		return nil, err
	}

	// Require verified terminal RUN_PHASE_SUCCEEDED before promoting any output tree.
	var rawSnap *os_build.RunSnapshot
	if inMemory {
		rawSnap = run.rawSnapshot()
	}
	if rawSnap == nil {
		rawSnap, err = os_build.InspectRun(ctx, child.WorldState, plan)
		if err != nil {
			return nil, err
		}
		applyPersistedRunRecordState(rawSnap, rec, true)
		if attachErr := attachPersistedHandoffOutputs(ctx, child.WorldState, rawSnap, rec); attachErr != nil {
			return nil, attachErr
		}
	}
	if rawSnap == nil || rawSnap.Phase != os_build.PhaseSucceeded || !rawSnap.OutputsVerified {
		return nil, errors.Wrap(os_build.ErrBuildFailed, "cannot promote artifact before verified terminal success")
	}
	artifactName := strings.TrimSpace(req.GetArtifactName())
	if artifactName == "" {
		artifactName = plan.PrimaryOutputTree
	}

	// Delegate to ChildSpace.PromoteVerifiedOutputs which enforces persisted PromoteTargets.
	ts := s.nowFn()
	promotedRef, err := promoteChild.PromoteVerifiedOutputs(ctx, s.parentEngine, rawSnap, artifactName, targetKey, ts)
	if err != nil {
		return nil, err
	}

	// Broadcast the updated snapshot when in memory and return the immutable promoted root ref.
	var updatedProto *BuildRunSnapshot
	if inMemory {
		run.recordPromoted(targetKey)
		updatedProto = runSnapshotToProto(run.plan, rawSnap, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), ts)
		run.publish(updatedProto, rawSnap)
	} else {
		updatedProto = runSnapshotToProto(plan, rawSnap, rec.GetDeviceKey(), rec.GetWorkerKey(), rec.GetClusterKey(), rec.GetPromoteTargets(), []string{targetKey}, ts)
	}
	var manifestDigest string
	if m := rawSnap.Artifacts[artifactName]; m != nil {
		manifestDigest = m.Digest
	}
	return &PromoteArtifactResponse{
		TargetObjectKey: targetKey,
		RootRef:         promotedRef.MarshalString(),
		ManifestDigest:  manifestDigest,
		Snapshot:        updatedProto.CloneVT(),
	}, nil
}

// ListBuildRuns returns known build runs for this Space, optionally filtered by
// workspace_key and sorted newest first.
func (s *Service) ListBuildRuns(ctx context.Context, req *ListBuildRunsRequest) (*ListBuildRunsResponse, error) {
	// Enforce Space caller authorization and validate optional workspace_key filter.
	if err := s.requireCaller(ctx); err != nil {
		return nil, err
	}
	var filterKey string
	if raw := strings.TrimSpace(req.GetWorkspaceKey()); raw != "" {
		cleanKey, err := os_space.ValidateObjectKey(raw)
		if err != nil {
			return nil, err
		}
		filterKey = cleanKey
	}

	// Copy snapshots from all matching runs and sort newest first outside the lock.
	s.mu.RLock()
	runs := make([]*managedRun, 0, len(s.runs))
	for _, r := range s.runs {
		if filterKey != "" && r.plan.WorkspaceKey != filterKey {
			continue
		}
		runs = append(runs, r)
	}
	s.mu.RUnlock()
	snaps := make([]*BuildRunSnapshot, 0, len(runs))
	seenRunIDs := make(map[string]struct{}, len(runs))
	for _, r := range runs {
		if snap := r.snapshot(); snap != nil {
			snaps = append(snaps, snap)
			seenRunIDs[snap.GetRunId()] = struct{}{}
		}
	}

	// Merge persisted parent-World BuildOperations so runs remain discoverable
	// after daemon restarts without mounting every child Space eagerly.
	if persistedOps, perr := listBuildOperations(ctx, s.parentWS, filterKey); perr == nil {
		for _, op := range persistedOps {
			runID := strings.TrimSpace(op.GetRunId())
			if runID == "" {
				continue
			}
			if _, dup := seenRunIDs[runID]; dup {
				continue
			}
			if snap := buildRunSnapshotFromOperation(op); snap != nil {
				snaps = append(snaps, snap)
				seenRunIDs[runID] = struct{}{}
			}
		}
	}
	sortSnapshotsNewestFirst(snaps)
	return &ListBuildRunsResponse{Runs: snaps}, nil
}

// buildFrozenPlan constructs an os_build.Plan in whole or graph mode (running
// make show-info inside Bubblewrap for graph mode).
func (s *Service) buildFrozenPlan(
	ctx context.Context,
	req *PlanBuildRequest,
	resolved *ResolvedWorkspace,
	runID string,
	runSpace *IsolatedRunSpace,
	materialized map[string]*block.BlockRef,
) (*os_build.Plan, *os_build_showinfo.PackageGraph, error) {
	// Plan whole-image builds via os_build.PlanWholeBuildWithVerifier using the
	// shared ToolRootVerifier, folding any verified SPACEWAVE_OS provider pins.
	if resolved.Spec.Mode == os_build.BuildModeWhole {
		plan, err := os_build.PlanWholeBuildWithVerifier(
			resolved.Spec,
			runID,
			runSpace.ChildSpaceID,
			materialized,
			s.toolRootVerifier,
		)
		if err != nil {
			return nil, nil, err
		}
		if resolved.ProviderPinsDigest != "" {
			plan.InputDigest = resolved.InputDigest
			plan.PlanDigest = combinePlanDigest(plan.PlanDigest, resolved.ProviderPinsDigest)
		}
		return plan, nil, nil
	}

	// Evaluate Buildroot make show-info inside a Bubblewrap sandbox (never host fallback).
	if s.showInfoEval == nil {
		return nil, nil, errors.Wrap(ErrShowInfoFailed, "no sandboxed show-info evaluator configured")
	}
	showReq := ShowInfoRequest{
		RunID:              runID,
		ParentSpaceID:      s.parentSpaceID,
		ChildWS:            runSpace.Child.WorldState,
		Spec:               resolved.Spec,
		MaterializedInputs: materialized,
		ToolRootVerifier:   s.toolRootVerifier,
	}
	var rawShowInfo, resolvedConfig []byte
	var fromOldDefConfig bool
	if resEval, ok := s.showInfoEval.(ResolvedShowInfoEvaluator); ok {
		res, err := resEval.EvaluateShowInfoResult(ctx, showReq)
		if err != nil {
			return nil, nil, err
		}
		rawShowInfo = res.RawJSON
		if len(res.ResolvedConfig) > 0 {
			resolvedConfig = res.ResolvedConfig
			fromOldDefConfig = true
		}
	} else {
		var err error
		rawShowInfo, err = s.showInfoEval.EvaluateShowInfo(ctx, showReq)
		if err != nil {
			return nil, nil, err
		}
	}

	// Validate real Buildroot show-info JSON, ensure shared downloads cache
	// archives are verified and frozen, collect scoped dl/patch/hash pins,
	// and partition Buildroot .config via os_build.BuildConfigPins for per-package reuse.
	prelimGraph, err := os_build.ValidateRealShowInfo(rawShowInfo, resolved.Pins)
	if err != nil {
		return nil, nil, errors.Wrapf(ErrShowInfoFailed, "parse make show-info: %v", err)
	}
	if err := ensureSharedDownloadsForGraph(
		ctx,
		s.parentEngine,
		s.parentWS,
		runSpace.Child,
		resolved,
		materialized,
		prelimGraph,
		s.toolRoot,
		s.downloadFetcher,
		s.nowFn(),
	); err != nil {
		return nil, nil, err
	}
	if len(resolvedConfig) == 0 {
		resolvedConfig = extractComposedBuildrootConfig(resolved.Sources)
	}
	scoped, err := prepareGraphScopedInputs(
		ctx,
		s.parentWS,
		runSpace.Child,
		resolved,
		materialized,
		prelimGraph,
		resolvedConfig,
		fromOldDefConfig,
		s.nowFn(),
	)
	if err != nil {
		return nil, nil, err
	}

	// Recompute authoritative per-package ReuseKeys from partitioned BuildConfigPins.
	graph := prelimGraph
	configPinsAuthoritative := false
	if len(resolvedConfig) > 0 {
		partitionedPins, perr := os_build.BuildConfigPins(resolvedConfig, prelimGraph, scoped.basePins)
		if perr != nil {
			return nil, nil, errors.Wrapf(ErrShowInfoFailed, "partition buildroot config pins: %v", perr)
		}
		graph, err = os_build.ValidateRealShowInfo(rawShowInfo, partitionedPins)
		if err != nil {
			return nil, nil, errors.Wrapf(ErrShowInfoFailed, "parse partitioned make show-info: %v", err)
		}
		configPinsAuthoritative = true
	} else if scoped.hasExtraPins {
		graph, err = os_build.ValidateRealShowInfo(rawShowInfo, scoped.basePins)
		if err != nil {
			return nil, nil, errors.Wrapf(ErrShowInfoFailed, "parse enriched make show-info: %v", err)
		}
	}

	// Synthesize frozen Targets, verify and seed eligible cached outputs into
	// this child Space, and freeze the authoritative PreviewPlan against ONLY
	// what was actually verified and seeded.
	prevGraph, pkgCandidates := s.collectCandidatePackageCache(
		ctx,
		req.GetPreviousRunId(),
		resolved.WorkspaceKey,
	)
	graphOpts := os_build.GraphPlanOptions{
		RequestedPackages:         slices.Clone(req.GetRequestedPackages()),
		SkipBaseInputsForPackages: scoped.skipPkgBase,
		PackageInputs:             scoped.pkgInputs,
		PackageMaterialized:       scoped.pkgMat,
		SkipBaseInputsForAssemble: scoped.skipAssembleBase,
		AssembleInputs:            scoped.assembleInputs,
		AssembleMaterialized:      scoped.assembleMat,
		ToolRootVerifier:          s.toolRootVerifier,
		ConfigPinsAuthoritative:   configPinsAuthoritative,
	}
	plan, err := os_build.PlanGraphBuild(
		resolved.Spec,
		runID,
		runSpace.ChildSpaceID,
		materialized,
		graph,
		prevGraph,
		nil,
		graphOpts,
	)
	if err != nil {
		return nil, nil, err
	}
	if seededCache := s.seedVerifiedPackageCache(
		ctx,
		runSpace.Child,
		graph,
		plan,
		pkgCandidates,
		s.nowFn(),
	); len(seededCache) > 0 {
		plan, err = os_build.PlanGraphBuild(
			resolved.Spec,
			runID,
			runSpace.ChildSpaceID,
			materialized,
			graph,
			prevGraph,
			seededCache,
			graphOpts,
		)
		if err != nil {
			return nil, nil, err
		}
	}
	if resolved.ProviderPinsDigest != "" {
		plan.InputDigest = resolved.InputDigest
		plan.PlanDigest = combinePlanDigest(plan.PlanDigest, resolved.ProviderPinsDigest)
	}
	return plan, graph, nil
}

// checkFreshnessBeforeStart re-reads the saved workspace and verifies that its
// revision and pinned input digest still match run.plan.
func (s *Service) checkFreshnessBeforeStart(
	ctx context.Context,
	run *managedRun,
	expectedRev uint64,
) (*ResolvedWorkspace, error) {
	// Re-resolve the saved workspace without mutating expected_workspace_revision on planReq.
	checkReq := run.planReq.CloneVT()
	checkReq.ExpectedWorkspaceRevision = 0
	current, err := ResolvePinnedWorkspace(
		ctx,
		s.parentWS,
		s.parentSpaceID,
		checkReq,
		s.toolRoot,
		s.defaultEnvDigest,
		s.defaultResolver,
		s.entrypoints,
	)
	if err != nil {
		if errors.Is(err, ErrSourcePinMismatch) || errors.Is(err, ErrPlanStale) {
			s.publishStale(run, err.Error(), 0, "")
			return nil, errors.Wrap(ErrPlanStale, err.Error())
		}
		return nil, err
	}

	// Enforce both caller's expected revision and frozen Plan freshness.
	curRev := current.Workspace.GetDraftRevision()
	if expectedRev > 0 && curRev != expectedRev {
		reason := errors.Errorf("workspace revision %d does not match expected %d", curRev, expectedRev).Error()
		s.publishStale(run, reason, curRev, current.InputDigest)
		return nil, errors.Wrap(ErrPlanStale, reason)
	}
	if err := run.plan.CheckFreshness(curRev, current.InputDigest); err != nil {
		s.publishStale(run, err.Error(), curRev, current.InputDigest)
		return nil, errors.Wrap(ErrPlanStale, err.Error())
	}
	return current, nil
}

// startRunMonitor launches a background goroutine watching child Space World
// revisions via WaitSeqno (zero polling) until run reaches a terminal phase.
func (s *Service) startRunMonitor(run *managedRun) {
	// Create a cancellable monitor context bound to the service lifecycle.
	watchCtx, cancel := context.WithCancel(s.bgCtx)
	run.setWatchCancel(cancel)
	s.wg.Go(func() {
		defer cancel()
		s.monitorRunLoop(watchCtx, run)
	})
}

// monitorRunLoop watches child Space World revisions with WaitSeqno and
// broadcasts every snapshot transition until terminal completion or worker loss,
// disposing live child workers on terminal exit while preserving stored outputs.
func (s *Service) monitorRunLoop(ctx context.Context, run *managedRun) {
	// Subscribe to World revision sequence numbers and Worker loss without polling.
	rs := run.getRunSpace()
	if rs == nil || rs.Child == nil {
		return
	}
	childWS := rs.Child.WorldState
	childEngine := rs.Child.Engine

	// Publish the run after every World commit until it ends.
	var tasks map[string]*os_build.TaskSnapshot
	for {
		// Inspect the run at the current World revision.
		seqno, err := childWS.GetSeqno(ctx)
		if err != nil {
			return
		}
		rawSnap, err := os_build.InspectRun(ctx, childWS, run.plan)
		if err != nil {
			if ctx.Err() != nil {
				return
			}

			// Inspect again only once the World has changed.
			s.le.WithError(err).WithField("run-id", run.runID).Warn("inspect build run")
			if !s.waitRunChange(ctx, run, seqno, tasks) {
				return
			}
			continue
		}
		tasks = rawSnap.Tasks

		// Stop publishing non-cancel updates once CancelBuildRun has been requested (B4).
		if canceled, cancelReason := run.checkCancelRequested(); canceled {
			s.finalizeActiveCancel(run, rawSnap, cancelReason)
			return
		}

		// For BUILD_MODE_GRAPH runs, verify actual Forge execution against Plan.Preview (B1).
		if rawSnap.Phase == os_build.PhaseSucceeded && rawSnap.OutputsVerified && run.plan.Mode == os_build.BuildModeGraph {
			if err := s.auditGraphRunAndPersist(ctx, childEngine, run, rawSnap); err != nil {
				s.handleMonitorPostBuildError(ctx, childEngine, run, rawSnap, err.Error())
				return
			}
		}

		// For SPACEWAVE_OS builds with selected system sources, run AssembleForBuildRun
		// inside the same disposable child Space and Worker before reporting SUCCEEDED (B2/B4).
		if rawSnap.Phase == os_build.PhaseSucceeded && rawSnap.OutputsVerified && needsSystemSourcesAssembly(run.workspace) {
			if err := s.runAndPersistSystemSourcesHandoff(ctx, childEngine, childWS, run, rawSnap); err != nil {
				s.handleMonitorPostBuildError(ctx, childEngine, run, rawSnap, err.Error())
				return
			}
		}

		// Re-check cancellation before publishing terminal SUCCEEDED so cancel wins cleanly (B4).
		if canceled, cancelReason := run.checkCancelRequested(); canceled {
			s.finalizeActiveCancel(run, rawSnap, cancelReason)
			return
		}

		// Broadcast the verified snapshot, update per-child verified cache, and dispose live workers on terminal phase.
		proj := runSnapshotToProto(run.plan, rawSnap, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), s.nowFn())
		run.publish(proj, rawSnap)
		if rawSnap.Phase == os_build.PhaseSucceeded && rawSnap.OutputsVerified {
			s.recordVerifiedCache(run, rawSnap)
		} else if rawSnap.Phase == os_build.PhaseCanceled {
			s.recordCompletedCanceledPackages(ctx, childWS, run, rawSnap)
		}
		if isTerminalPhase(proj.GetPhase()) {
			run.releaseRunSpace()
			return
		}

		// Wait for the next World commit, ending with the run's Worker or this watch.
		if !s.waitRunChange(ctx, run, seqno, tasks) {
			return
		}
	}
}

// waitRunChange waits for a child World commit after seqno and returns true. It
// returns false once the run has ended: a lost Worker publishes and persists
// WORKER_LOST with the last known tasks, and a canceled watch releases the run
// space unless CancelBuildRun still needs it.
func (s *Service) waitRunChange(
	ctx context.Context,
	run *managedRun,
	seqno uint64,
	tasks map[string]*os_build.TaskSnapshot,
) bool {
	// Wait for either the next World commit or unexpected Worker loss.
	_, err := run.runner.WaitSeqnoOrWorkerLost(ctx, seqno+1)
	if err == nil {
		return true
	}

	// Publish and persist a lost Worker with the last known tasks.
	if errors.Is(err, os_build.ErrWorkerLost) {
		lostAt := s.nowFn()
		lostRaw := &os_build.RunSnapshot{
			RunID:             run.plan.RunID,
			JobKey:            run.plan.JobKey,
			ChildSpaceID:      run.plan.ChildSpaceID,
			PlanDigest:        run.plan.PlanDigest,
			WorkspaceRevision: run.plan.WorkspaceRevision,
			Phase:             os_build.PhaseWorkerLost,
			FailureReason:     os_build.ErrWorkerLost.Error(),
			Tasks:             tasks,
			TransitionedAt:    lostAt,
		}
		lostProto := runSnapshotToProto(
			run.plan,
			lostRaw,
			run.device.DeviceKey,
			run.device.WorkerKey,
			run.clusterKey,
			run.promoteTargets,
			run.promotedList(),
			lostAt,
		)
		run.publish(lostProto, lostRaw)
		s.persistRunFailure(run, os_build.ErrWorkerLost.Error(), lostAt)
	} else if canceled, _ := run.checkCancelRequested(); canceled {
		// CancelBuildRun stopped this watch and still needs the mounted Space
		// to drain the Forge Job and record the cancellation. It releases it.
		return false
	}

	// Dispose the live Worker of the ended run.
	run.releaseRunSpace()
	return false
}

// auditGraphRunAndPersist enforces os_build.AuditGraphRun before a graph run
// can report SUCCEEDED and persists GraphAuditVerified into BuildRunRecord (B1).
func (s *Service) auditGraphRunAndPersist(
	ctx context.Context,
	childEngine world.Engine,
	run *managedRun,
	rawSnap *os_build.RunSnapshot,
) error {
	// Verify every planned package execution matched PreviewPlan without false reuse.
	audit, err := os_build.AuditGraphRun(run.plan, rawSnap)
	if err != nil {
		return errors.Wrap(err, "graph execution audit failed")
	}
	if audit == nil || !audit.Matches {
		var detail string
		if audit != nil && len(audit.Mismatches) > 0 {
			detail = ": " + strings.Join(audit.Mismatches, "; ")
		}
		return errors.Wrapf(os_build.ErrBuildFailed, "graph execution audit did not match preview%s", detail)
	}
	if err := persistBuildRunGraphAuditVerified(ctx, childEngine, run.runID, s.parentSpaceID); err != nil {
		return errors.Wrap(err, "persist verified graph execution audit")
	}
	return nil
}

// runAndPersistSystemSourcesHandoff runs AssembleForBuildRun, attaches verified
// role outputs, and commits HandoffCompleted into BuildRunRecord (B2).
func (s *Service) runAndPersistSystemSourcesHandoff(
	ctx context.Context,
	childEngine world.Engine,
	childWS world.WorldState,
	run *managedRun,
	rawSnap *os_build.RunSnapshot,
) error {
	// Run real provider staging and fail closed on any assembly, attach, or persistence error.
	manifest, err := s.assembleSystemSourcesForRun(ctx, run, rawSnap)
	if err != nil {
		return errors.Wrap(err, "system sources assembly failed")
	}
	if canceled, reason := run.checkCancelRequested(); canceled {
		return errors.Wrap(os_build.ErrBuildCanceled, reason)
	}
	if err := attachHandoffOutputsToSnapshot(ctx, childWS, rawSnap, manifest); err != nil {
		return errors.Wrap(err, "attach verified handoff outputs")
	}
	if err := persistBuildRunHandoff(ctx, childEngine, run.runID, s.parentSpaceID, rawSnap, manifest); err != nil {
		return errors.Wrap(err, "persist verified handoff outputs")
	}
	run.setHandoffManifest(manifest)
	return nil
}

// handleMonitorPostBuildError resolves cancellation vs service-level failure or
// shutdown interruption after the board Forge Job finished, persisting durable
// state in BuildRunRecord before releasing the live child Space mount (B2/B4).
func (s *Service) handleMonitorPostBuildError(
	ctx context.Context,
	childEngine world.Engine,
	run *managedRun,
	rawSnap *os_build.RunSnapshot,
	reason string,
) {
	// If user cancellation triggered the abort, persist and publish CANCELED (never FAILED).
	if canceled, cancelReason := run.checkCancelRequested(); canceled {
		s.finalizeActiveCancel(run, rawSnap, cancelReason)
		return
	}

	// Persist durable failure using a bounded detached context so shutdown interruptions record failure.
	if ctx.Err() != nil {
		reason = "build interrupted before verification completed: " + reason
	}
	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancelPersist()
	failedAt := s.nowFn()
	_ = persistBuildRunFailed(persistCtx, childEngine, run.runID, s.parentSpaceID, reason, failedAt)
	s.publishFailed(run, reason, rawSnap.Tasks, failedAt)
	run.releaseRunSpace()
}

// watchReconnectedRun mounts req.ChildSpaceId via Provisioner.OpenRunSpace,
// loads the persisted BuildRunRecord, and streams live/terminal snapshots via
// WaitSeqno until terminal completion or cancellation.
func (s *Service) watchReconnectedRun(
	ctx context.Context,
	req *WatchBuildRunRequest,
	strm SRPCOSBuildService_WatchBuildRunStream,
) error {
	// Require a child_space_id and Provisioner to reconnect after a restart.
	childSpaceID := strings.TrimSpace(req.GetChildSpaceId())
	if childSpaceID == "" || s.provisioner == nil {
		return errors.Wrapf(ErrRunNotFound, "run %q", req.GetRunId())
	}
	child, release, err := s.provisioner.OpenRunSpace(ctx, childSpaceID)
	if err != nil {
		return err
	}
	defer release()

	// Load the persisted BuildRunRecord enforcing strict P0-1 parent Space ownership.
	rec, err := loadBuildRunRecord(ctx, child.WorldState, req.GetRunId(), s.parentSpaceID, childSpaceID)
	if err != nil {
		return err
	}
	if wantJob := strings.TrimSpace(req.GetJobKey()); wantJob != "" && wantJob != rec.GetJobKey() {
		return errors.Wrapf(ErrRunNotFound, "job_key %q does not match persisted run %q", wantJob, rec.GetRunId())
	}
	plan := planFromRunRecord(rec)

	// Stream snapshots on every child World revision via WaitSeqno, reloading
	// BuildRunRecord each iteration so handoff/audit/failure/cancel commits are observed (B2).
	var lastSent *BuildRunSnapshot
	sawRunning := false
	devicePeerCache := make(map[string]string)
	for {
		// Ask whether this process works on the run before reading its state. A
		// run commits its result before it ends, so a run that has ended by now
		// shows its result below.
		runActive := defaultHostRecoveryGate.isRunActive(s.parentSpaceID, req.GetRunId())
		seqno, err := child.WorldState.GetSeqno(ctx)
		if err != nil {
			return err
		}
		latestRec, err := loadBuildRunRecord(ctx, child.WorldState, req.GetRunId(), s.parentSpaceID, childSpaceID)
		if err != nil {
			return err
		}
		if latestRec.GetCanceled() {
			reason := strings.TrimSpace(latestRec.GetCancelReason())
			if reason == "" {
				reason = "canceled before start"
			}
			canceledRaw := &os_build.RunSnapshot{
				RunID:             plan.RunID,
				JobKey:            plan.JobKey,
				ChildSpaceID:      plan.ChildSpaceID,
				PlanDigest:        plan.PlanDigest,
				WorkspaceRevision: plan.WorkspaceRevision,
				Phase:             os_build.PhaseCanceled,
				FailureReason:     reason,
				TransitionedAt:    os_build.LatestTime(latestRec.GetTransitionedAt().AsTime()),
			}
			proj := runSnapshotToProto(
				plan,
				canceledRaw,
				latestRec.GetDeviceKey(),
				latestRec.GetWorkerKey(),
				latestRec.GetClusterKey(),
				latestRec.GetPromoteTargets(),
				nil,
				s.nowFn(),
			)
			if proj.GetPreview().GetPlanDigest() == "" && latestRec.GetPreview().GetPlanDigest() != "" {
				proj.Preview = latestRec.GetPreview().CloneVT()
			}
			return strm.Send(proj)
		}
		rawSnap, err := os_build.InspectRun(ctx, child.WorldState, plan)
		if err != nil {
			if latestRec.GetFailed() {
				reason := strings.TrimSpace(latestRec.GetFailureReason())
				if reason == "" {
					reason = "build failed"
				}
				failRaw := &os_build.RunSnapshot{
					RunID:             plan.RunID,
					JobKey:            plan.JobKey,
					ChildSpaceID:      plan.ChildSpaceID,
					PlanDigest:        plan.PlanDigest,
					WorkspaceRevision: plan.WorkspaceRevision,
					Phase:             os_build.PhaseFailed,
					FailureReason:     reason,
					TransitionedAt:    os_build.LatestTime(latestRec.GetTransitionedAt().AsTime()),
				}
				proj := runSnapshotToProto(
					plan,
					failRaw,
					latestRec.GetDeviceKey(),
					latestRec.GetWorkerKey(),
					latestRec.GetClusterKey(),
					latestRec.GetPromoteTargets(),
					nil,
					s.nowFn(),
				)
				if proj.GetPreview().GetPlanDigest() == "" && latestRec.GetPreview().GetPlanDigest() != "" {
					proj.Preview = latestRec.GetPreview().CloneVT()
				}
				return strm.Send(proj)
			}
			return err
		}
		applyPersistedRunRecordState(rawSnap, latestRec, !sawRunning)
		// Only the owning host knows whether its local ephemeral worker died;
		// never declare WORKER_LOST on a foreign host or while a sibling Service
		// in this process actively owns the run.
		if (rawSnap.Phase == os_build.PhaseRunning || rawSnap.Phase == os_build.PhaseVerifying) &&
			s.isDeviceOwnedByHost(ctx, latestRec.GetDeviceKey(), devicePeerCache) &&
			!runActive {
			rawSnap.Phase = os_build.PhaseWorkerLost
			rawSnap.TransitionedAt = s.recordReconnectWorkerLost(ctx, child.Engine, latestRec)
			rawSnap.OutputsVerified = false
			if strings.TrimSpace(rawSnap.FailureReason) == "" {
				rawSnap.FailureReason = "host restarted before build completed; ephemeral run worker was lost"
			}
		}
		if rawSnap.Phase == os_build.PhaseRunning {
			sawRunning = true
		}
		if attachErr := attachPersistedHandoffOutputs(ctx, child.WorldState, rawSnap, latestRec); attachErr != nil {
			return attachErr
		}
		proj := runSnapshotToProto(
			plan,
			rawSnap,
			latestRec.GetDeviceKey(),
			latestRec.GetWorkerKey(),
			latestRec.GetClusterKey(),
			latestRec.GetPromoteTargets(),
			nil,
			s.nowFn(),
		)
		if proj.GetPreview().GetPlanDigest() == "" && latestRec.GetPreview().GetPlanDigest() != "" {
			proj.Preview = latestRec.GetPreview().CloneVT()
		}
		if lastSent == nil || !proj.EqualVT(lastSent) {
			if err := strm.Send(proj); err != nil {
				return err
			}
			lastSent = proj
			if isTerminalPhase(proj.GetPhase()) {
				return nil
			}
		}
		if _, err := child.WorldState.WaitSeqno(ctx, seqno+1); err != nil {
			return err
		}
	}
}

// recordReconnectWorkerLost returns when this host found the run of rec lost. A
// caller with writer authority records the first such time in the child Space, so
// later reconnects repeat it. Any other caller gets the recorded or current time.
func (s *Service) recordReconnectWorkerLost(ctx context.Context, childEngine world.Engine, rec *BuildRunRecord) time.Time {
	// Reuse the recorded time, and leave the child Space alone for a reader.
	if recorded := os_build.LatestTime(rec.GetTransitionedAt().AsTime()); !recorded.IsZero() {
		return recorded
	}
	lostAt := s.nowFn()
	if s.requireWriter(ctx) != nil {
		return lostAt
	}

	// Record the loss, reporting the current time when the write fails.
	recorded, err := persistBuildRunWorkerLost(ctx, childEngine, rec.GetRunId(), s.parentSpaceID, lostAt)
	if err != nil {
		s.le.WithError(err).Warn("record lost build worker")
		return lostAt
	}
	return recorded
}

// resolveChildWorldAndPlan returns the child WorldState, Plan, and persisted
// BuildRunRecord for runID from an active in-memory mount or via OpenRunSpace
// (enforcing strict P0-1 parent Space ownership on every reconnect).
func (s *Service) resolveChildWorldAndPlan(
	ctx context.Context,
	runID string,
	childSpaceID string,
) (world.WorldState, *os_build.Plan, *BuildRunRecord, func(), error) {
	// Prefer a still-mounted active run when present, else open its preserved child Space.
	cleanSpaceID := strings.TrimSpace(childSpaceID)
	if run, ok := s.getRun(runID); ok {
		if rs := run.getRunSpace(); rs != nil && rs.Child != nil {
			return rs.Child.WorldState, run.plan, nil, func() {}, nil
		}
		if cleanSpaceID == "" {
			cleanSpaceID = run.plan.ChildSpaceID
		}
	}
	if cleanSpaceID == "" || s.provisioner == nil {
		return nil, nil, nil, nil, errors.Wrapf(ErrRunNotFound, "run %q", runID)
	}

	// Open the preserved child Space and enforce P0-1 ParentSpaceId ownership.
	child, release, err := s.provisioner.OpenRunSpace(ctx, cleanSpaceID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	rec, err := loadBuildRunRecord(ctx, child.WorldState, runID, s.parentSpaceID, cleanSpaceID)
	if err != nil {
		release()
		return nil, nil, nil, nil, err
	}
	return child.WorldState, planFromRunRecord(rec), rec, release, nil
}

// cancelReconnectedRun cancels a build run after a daemon restart using its
// persisted child Space BuildRunRecord, enforcing strict P0-1 parent ownership.
func (s *Service) cancelReconnectedRun(
	ctx context.Context,
	runID string,
	childSpaceID string,
	cancelReason string,
) (*CancelBuildRunResponse, error) {
	// Require child_space_id and Provisioner to reconnect after a restart.
	cleanSpaceID := strings.TrimSpace(childSpaceID)
	if cleanSpaceID == "" || s.provisioner == nil {
		return nil, errors.Wrapf(ErrRunNotFound, "run %q", runID)
	}
	child, release, err := s.provisioner.OpenRunSpace(ctx, cleanSpaceID)
	if err != nil {
		return nil, err
	}
	defer release()

	// Verify strict P0-1 parent Space ownership on the persisted BuildRunRecord.
	rec, err := loadBuildRunRecord(ctx, child.WorldState, runID, s.parentSpaceID, cleanSpaceID)
	if err != nil {
		return nil, err
	}
	plan := planFromRunRecord(rec)

	// If the run never submitted a Forge Job, persist pre-start cancellation and return CANCELED.
	jobObj, exists, err := child.WorldState.GetObject(ctx, plan.JobKey)
	world.ReleaseObjectState(jobObj)
	if err != nil {
		return nil, err
	}
	if !exists {
		canceledAt := s.nowFn()
		if perr := persistBuildRunCanceled(ctx, child.Engine, plan.RunID, s.parentSpaceID, cancelReason, canceledAt); perr != nil {
			return nil, perr
		}
		s.markOperationCanceled(plan.RunID, cancelReason)
		canceledRaw := &os_build.RunSnapshot{
			RunID:             plan.RunID,
			JobKey:            plan.JobKey,
			ChildSpaceID:      plan.ChildSpaceID,
			PlanDigest:        plan.PlanDigest,
			WorkspaceRevision: plan.WorkspaceRevision,
			Phase:             os_build.PhaseCanceled,
			FailureReason:     cancelReason,
			TransitionedAt:    canceledAt,
		}
		proj := runSnapshotToProto(plan, canceledRaw, rec.GetDeviceKey(), rec.GetWorkerKey(), rec.GetClusterKey(), rec.GetPromoteTargets(), nil, s.nowFn())
		return &CancelBuildRunResponse{Snapshot: proj.CloneVT()}, nil
	}

	// Return already-persisted terminal states cleanly before attempting job cancellation.
	if rec.GetCanceled() {
		reason := strings.TrimSpace(rec.GetCancelReason())
		if reason == "" {
			reason = cancelReason
		}
		s.markOperationCanceled(plan.RunID, reason)
		canceledRaw := &os_build.RunSnapshot{
			RunID:             plan.RunID,
			JobKey:            plan.JobKey,
			ChildSpaceID:      plan.ChildSpaceID,
			PlanDigest:        plan.PlanDigest,
			WorkspaceRevision: plan.WorkspaceRevision,
			Phase:             os_build.PhaseCanceled,
			FailureReason:     reason,
			TransitionedAt:    os_build.LatestTime(rec.GetTransitionedAt().AsTime()),
		}
		proj := runSnapshotToProto(plan, canceledRaw, rec.GetDeviceKey(), rec.GetWorkerKey(), rec.GetClusterKey(), rec.GetPromoteTargets(), nil, s.nowFn())
		return &CancelBuildRunResponse{Snapshot: proj.CloneVT()}, nil
	}
	if rec.GetFailed() {
		failRaw := &os_build.RunSnapshot{
			RunID:             plan.RunID,
			JobKey:            plan.JobKey,
			ChildSpaceID:      plan.ChildSpaceID,
			PlanDigest:        plan.PlanDigest,
			WorkspaceRevision: plan.WorkspaceRevision,
			Phase:             os_build.PhaseFailed,
			FailureReason:     rec.GetFailureReason(),
			TransitionedAt:    os_build.LatestTime(rec.GetTransitionedAt().AsTime()),
		}
		proj := runSnapshotToProto(plan, failRaw, rec.GetDeviceKey(), rec.GetWorkerKey(), rec.GetClusterKey(), rec.GetPromoteTargets(), nil, s.nowFn())
		return &CancelBuildRunResponse{Snapshot: proj.CloneVT()}, nil
	}

	// Construct a child runner for the persisted Forge Job and cancel it cleanly.
	cancelPolicy := buildRunChildPolicy(rec.GetChildSpaceId(), s.parentSpaceID, nil, nil)
	cancelChild, err := os_build.NewChildSpace(cancelPolicy, child.Engine, child.WorldState, s.authorizer.WriterPeerID())
	if err != nil {
		return nil, err
	}
	runner, err := os_build.NewRunner(s.le, cancelChild, rec.GetClusterKey(), nil, nil)
	if err != nil {
		return nil, err
	}

	// Cancel the detached Forge Job directly without blocking on a dead task_controller,
	// and never return SUCCEEDED for an incomplete or canceled run (B4).
	rawSnap, err := runner.CancelDetached(ctx, plan, cancelReason)
	if err != nil && !errors.Is(err, os_build.ErrBuildCanceled) {
		return nil, err
	}
	if rawSnap == nil {
		return nil, err
	}
	if rawSnap.Phase == os_build.PhaseSucceeded {
		if (!rec.GetRequiresSystemSourcesHandoff() || rec.GetHandoffCompleted()) &&
			(!rec.GetRequiresGraphAudit() || rec.GetGraphAuditVerified()) {
			if attachErr := attachPersistedHandoffOutputs(ctx, child.WorldState, rawSnap, rec); attachErr != nil {
				return nil, attachErr
			}
			proj := runSnapshotToProto(plan, rawSnap, rec.GetDeviceKey(), rec.GetWorkerKey(), rec.GetClusterKey(), rec.GetPromoteTargets(), nil, s.nowFn())
			return &CancelBuildRunResponse{Snapshot: proj.CloneVT()}, nil
		}
		rawSnap.Phase = os_build.PhaseCanceled
		rawSnap.OutputsVerified = false
		rawSnap.FailureReason = cancelReason
	}
	if rawSnap.FailureReason == "" {
		rawSnap.FailureReason = cancelReason
	}
	if rawSnap.Phase == os_build.PhaseCanceled {
		rawSnap.TransitionedAt = s.nowFn()
		_ = persistBuildRunCanceled(ctx, child.Engine, plan.RunID, s.parentSpaceID, rawSnap.FailureReason, rawSnap.TransitionedAt)
		s.markOperationCanceled(plan.RunID, rawSnap.FailureReason)
	}
	proj := runSnapshotToProto(plan, rawSnap, rec.GetDeviceKey(), rec.GetWorkerKey(), rec.GetClusterKey(), rec.GetPromoteTargets(), nil, s.nowFn())
	return &CancelBuildRunResponse{Snapshot: proj.CloneVT()}, nil
}

// publishDenied updates run to RUN_PHASE_ACCESS_DENIED at deniedAt and wakes watchers.
func (s *Service) publishDenied(run *managedRun, reason, subject string, deniedAt time.Time) {
	// Publish the refusal with its typed evidence.
	raw := &os_build.RunSnapshot{
		RunID:             run.plan.RunID,
		JobKey:            run.plan.JobKey,
		ChildSpaceID:      run.plan.ChildSpaceID,
		PlanDigest:        run.plan.PlanDigest,
		WorkspaceRevision: run.plan.WorkspaceRevision,
		Phase:             os_build.PhaseAccessDenied,
		FailureReason:     reason,
		TransitionedAt:    deniedAt,
	}
	proj := runSnapshotToProto(run.plan, raw, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), deniedAt)
	proj.Outcome = &BuildRunSnapshot_AccessDenied{
		AccessDenied: &RunOutcomeAccessDenied{Reason: reason, DeniedSubject: subject},
	}
	run.publish(proj, raw)
}

// publishStale updates run to RUN_PHASE_STALE with revision/digest diff details.
func (s *Service) publishStale(run *managedRun, reason string, currentRev uint64, currentDigest string) {
	raw := &os_build.RunSnapshot{
		RunID:             run.plan.RunID,
		JobKey:            run.plan.JobKey,
		ChildSpaceID:      run.plan.ChildSpaceID,
		PlanDigest:        run.plan.PlanDigest,
		WorkspaceRevision: run.plan.WorkspaceRevision,
		Phase:             os_build.PhaseStale,
		FailureReason:     reason,
	}
	proj := runSnapshotToProto(run.plan, raw, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), s.nowFn())
	proj.Outcome = &BuildRunSnapshot_Stale{
		Stale: &RunOutcomeStale{
			Reason:             reason,
			PlannedRevision:    run.plan.WorkspaceRevision,
			CurrentRevision:    currentRev,
			PlannedInputDigest: run.plan.InputDigest,
			CurrentInputDigest: currentDigest,
		},
	}
	run.publish(proj, raw)
}

// requireCaller enforces Space caller binding (fails closed if Authorizer is nil).
func (s *Service) requireCaller(ctx context.Context) error {
	if s.authorizer == nil {
		return errors.Wrap(ErrAccessDenied, "authorizer is not configured")
	}
	if err := s.authorizer.CheckCaller(ctx); err != nil {
		return errors.Wrap(ErrAccessDenied, err.Error())
	}
	return nil
}

// hostPeerID returns the executing host's Space session peer ID for self-peer
// Device validation, or empty when no authorizer peer is configured.
func (s *Service) hostPeerID() string {
	if s.authorizer == nil {
		return ""
	}
	return strings.TrimSpace(s.authorizer.WriterPeerID().String())
}

// requireWriter enforces both Space caller binding and writer/owner authority.
func (s *Service) requireWriter(ctx context.Context) error {
	if err := s.requireCaller(ctx); err != nil {
		return err
	}
	if err := s.authorizer.CheckWriter(ctx); err != nil {
		return errors.Wrap(ErrWriteDenied, err.Error())
	}
	return nil
}

// getRun looks up a managed run by ID under read lock.
func (s *Service) getRun(runID string) (*managedRun, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.runs[strings.TrimSpace(runID)]
	return r, ok
}

// cancelOutcome classifies the atomic state transition inside requestCancelAtomic.
type cancelOutcome uint8

const (
	cancelActiveJob cancelOutcome = iota
	cancelClaimedPlanned
	cancelPendingSubmit
	cancelAlreadyTerminal
)

// claimStart atomically transitions a RUN_PHASE_PLANNED run into its single
// submission slot so concurrent StartBuild and CancelBuildRun calls are strictly serialized.
func (r *managedRun) claimStart() error {
	var claimErr error
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		phase := r.latest.GetPhase()
		if r.started || r.cancelRequested || phase != RunPhase_RUN_PHASE_PLANNED {
			claimErr = errors.Wrapf(os_build.ErrInvalidSpec, "run %q is in phase %s, cannot start", r.runID, phase.String())
			return
		}
		r.started = true
	})
	return claimErr
}

// requestCancelAtomic serializes CancelBuildRun against concurrent StartBuild on
// a PLANNED run under r.bcast's mutex (P1-2).
func (r *managedRun) requestCancelAtomic(
	canceledProto *BuildRunSnapshot,
	canceledRaw *os_build.RunSnapshot,
	reason string,
) (cancelOutcome, *BuildRunSnapshot) {
	// Inspect and update phase/started/cancelRequested atomically under r.bcast.
	var outcome cancelOutcome
	var cur *BuildRunSnapshot
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Dispatch based on current phase and whether StartBuild already claimed submission.
		phase := r.latest.GetPhase()
		if isTerminalPhase(phase) {
			outcome = cancelAlreadyTerminal
			cur = r.latest.CloneVT()
			return
		}
		if phase == RunPhase_RUN_PHASE_PLANNED && !r.started {
			r.started = true
			r.cancelRequested = true
			r.cancelReason = reason
			r.latest = canceledProto.CloneVT()
			r.rawSnap = canceledRaw
			broadcast()
			outcome = cancelClaimedPlanned
			cur = r.latest.CloneVT()
			return
		}
		if phase == RunPhase_RUN_PHASE_PLANNED && r.started {
			r.cancelRequested = true
			r.cancelReason = reason
			outcome = cancelPendingSubmit
			cur = r.latest.CloneVT()
			return
		}
		r.cancelRequested = true
		r.cancelReason = reason
		outcome = cancelActiveJob
		cur = r.latest.CloneVT()
	})
	return outcome, cur
}

// checkCancelRequested reports whether CancelBuildRun was requested while
// StartBuild was mid-flight.
func (r *managedRun) checkCancelRequested() (bool, string) {
	// Read cancelRequested and cancelReason under r.bcast's mutex.
	var requested bool
	var reason string
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		requested = r.cancelRequested
		reason = r.cancelReason
	})
	return requested, reason
}

// publishRunningUnlessCanceled atomically publishes RUNNING under r.bcast only
// when CancelBuildRun has not already been requested (P1-2).
func (r *managedRun) publishRunningUnlessCanceled(
	runningProto *BuildRunSnapshot,
	submitSnap *os_build.RunSnapshot,
) (bool, string) {
	// Check cancelRequested and publish RUNNING in one critical section.
	var canceled bool
	var reason string
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Abort publishing RUNNING if CancelBuildRun already latched cancelRequested.
		if r.cancelRequested {
			canceled = true
			reason = r.cancelReason
			return
		}
		r.latest = runningProto.CloneVT()
		r.rawSnap = submitSnap
		broadcast()
	})
	return canceled, reason
}

// waitForExitPlanned blocks on r.bcast without polling until an in-flight
// StartBuild publishes a non-PLANNED snapshot after cancelRequested was set.
func (r *managedRun) waitForExitPlanned(ctx context.Context) (*BuildRunSnapshot, error) {
	// Wait on broadcast channel until latest phase leaves RUN_PHASE_PLANNED.
	for {
		var snap *BuildRunSnapshot
		var waitCh <-chan struct{}
		r.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			snap = r.latest.CloneVT()
			waitCh = getWaitCh()
		})
		if snap != nil && snap.GetPhase() != RunPhase_RUN_PHASE_PLANNED {
			return snap, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waitCh:
		}
	}
}

// getRunSpace returns the active mounted IsolatedRunSpace under r.bcast's lock,
// or nil after terminal disposal.
func (r *managedRun) getRunSpace() *IsolatedRunSpace {
	var rs *IsolatedRunSpace
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		rs = r.runSpace
	})
	return rs
}

// settleCanceledAt returns the run's cancellation time, which the first caller
// sets to now. The monitor and CancelBuildRun can both finalize one cancel, and
// each must record and publish the same time.
func (r *managedRun) settleCanceledAt(now time.Time) time.Time {
	var at time.Time
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if r.canceledAt.IsZero() {
			r.canceledAt = now
		}
		at = r.canceledAt
	})
	return at
}

// releaseRunSpace idempotently stops child workers and releases the mounted
// child Space while preserving all stored child Space outputs (P1-1).
func (r *managedRun) releaseRunSpace() {
	var rs *IsolatedRunSpace
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		rs = r.runSpace
		r.runSpace = nil
	})
	if rs != nil && rs.Release != nil {
		rs.Release()
	}
	if r.unregActiveRun != nil {
		r.unregActiveRun()
	}
}

// finalizePreStartCancel persists and broadcasts RUN_PHASE_CANCELED when
// CancelBuildRun arrived during StartBuild before submission, then disposes the worker mount.
func (s *Service) finalizePreStartCancel(_ context.Context, run *managedRun, reason string) {
	// Persist cancellation in the disposable child Space using a bounded context before disposal.
	canceledAt := s.nowFn()
	if rs := run.getRunSpace(); rs != nil && rs.Child != nil && rs.Child.Engine != nil {
		persistCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = persistBuildRunCanceled(persistCtx, rs.Child.Engine, run.runID, s.parentSpaceID, reason, canceledAt)
		cancel()
	}

	// Publish the terminal CANCELED snapshot, dispose the child, and sync the parent BuildOperation.
	canceledRaw := &os_build.RunSnapshot{
		RunID:             run.plan.RunID,
		JobKey:            run.plan.JobKey,
		ChildSpaceID:      run.plan.ChildSpaceID,
		PlanDigest:        run.plan.PlanDigest,
		WorkspaceRevision: run.plan.WorkspaceRevision,
		Phase:             os_build.PhaseCanceled,
		FailureReason:     reason,
		TransitionedAt:    canceledAt,
	}
	canceledProto := runSnapshotToProto(
		run.plan,
		canceledRaw,
		run.device.DeviceKey,
		run.device.WorkerKey,
		run.clusterKey,
		run.promoteTargets,
		run.promotedList(),
		canceledAt,
	)
	run.publish(canceledProto, canceledRaw)
	run.releaseRunSpace()
	s.markOperationCanceled(run.runID, reason)
}

// pruneCompletedRunsLocked evicts the oldest disposed terminal run snapshots
// once s.runs exceeds maxRetainedRuns. Caller holds s.mu write lock.
func (s *Service) pruneCompletedRunsLocked() {
	// Skip pruning while within the bounded retention cap.
	if len(s.runs) <= maxRetainedRuns {
		return
	}
	type candidate struct {
		id string
		ts int64
	}
	var disposed []candidate
	for id, r := range s.runs {
		if r.getRunSpace() != nil {
			continue
		}
		snap := r.snapshot()
		if !isTerminalPhase(snap.GetPhase()) {
			continue
		}
		var sec int64
		if snap.GetUpdatedAt() != nil {
			sec = snap.GetUpdatedAt().AsTime().UnixNano()
		}
		disposed = append(disposed, candidate{id: id, ts: sec})
	}

	// Evict oldest disposed terminal snapshots first until within cap.
	slices.SortFunc(disposed, func(a, b candidate) int {
		if a.ts != b.ts {
			if a.ts < b.ts {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, b.id)
	})
	for _, c := range disposed {
		if len(s.runs) <= maxRetainedRuns {
			break
		}
		delete(s.runs, c.id)
	}
}

// setHandoffManifest stores the verified AssembleForBuildRun manifest under bcast's lock.
func (r *managedRun) setHandoffManifest(manifest *os_sources.HandoffManifest) {
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		r.handoffManifest = manifest
	})
}

// setWatchCancel records cancel under bcast's lock.
func (r *managedRun) setWatchCancel(cancel context.CancelFunc) {
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		r.watchCancel = cancel
	})
}

// cancelWatch copies and invokes the run's monitor cancel function outside lock.
func (r *managedRun) cancelWatch() {
	var cancel context.CancelFunc
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		cancel = r.watchCancel
		r.watchCancel = nil
	})
	if cancel != nil {
		cancel()
	}
}

// publish stores the latest proto and raw snapshots under bcast's lock and wakes
// watchers, enforcing terminal phase monotonicity so CANCELED/FAILED/SUCCEEDED
// can never be overwritten by a conflicting terminal phase (B4).
func (r *managedRun) publish(protoSnap *BuildRunSnapshot, rawSnap *os_build.RunSnapshot) {
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Preserve an already-published terminal phase unless updating metadata within the same phase.
		curPhase := r.latest.GetPhase()
		if isTerminalPhase(curPhase) && protoSnap.GetPhase() != curPhase {
			return
		}
		r.latest = protoSnap.CloneVT()
		r.rawSnap = rawSnap
		broadcast()
	})
}

// publishFailed updates run to RUN_PHASE_FAILED at failedAt and wakes watchers.
func (s *Service) publishFailed(run *managedRun, reason string, tasks map[string]*os_build.TaskSnapshot, failedAt time.Time) {
	// Publish the failure with the tasks observed so far.
	failRaw := &os_build.RunSnapshot{
		RunID:             run.plan.RunID,
		JobKey:            run.plan.JobKey,
		ChildSpaceID:      run.plan.ChildSpaceID,
		PlanDigest:        run.plan.PlanDigest,
		WorkspaceRevision: run.plan.WorkspaceRevision,
		Phase:             os_build.PhaseFailed,
		FailureReason:     reason,
		OutputsVerified:   false,
		Tasks:             tasks,
		TransitionedAt:    failedAt,
	}
	proj := runSnapshotToProto(run.plan, failRaw, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), failedAt)
	run.publish(proj, failRaw)
}

// persistRunFailure records a terminal service-level failure at failedAt into the
// run's child Space BuildRunRecord using a bounded background context before disposal.
func (s *Service) persistRunFailure(run *managedRun, reason string, failedAt time.Time) {
	// Persist terminal failure into the disposable child Space before mount disposal.
	rs := run.getRunSpace()
	if rs == nil || rs.Child == nil || rs.Child.Engine == nil {
		return
	}
	persistCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = persistBuildRunFailed(persistCtx, rs.Child.Engine, run.runID, s.parentSpaceID, reason, failedAt)
}

// finalizeActiveCancel persists and publishes RUN_PHASE_CANCELED (never
// RUN_PHASE_SUCCEEDED) for an active run canceled during Forge execution or
// post-board system-sources assembly, then disposes the live child mount (B4).
func (s *Service) finalizeActiveCancel(
	run *managedRun,
	drainedSnap *os_build.RunSnapshot,
	reason string,
) *BuildRunSnapshot {
	// Build a strictly CANCELED snapshot preserving task diagnostics while clearing OutputsVerified.
	var tasks map[string]*os_build.TaskSnapshot
	if drainedSnap != nil {
		tasks = drainedSnap.Tasks
	}
	canceledAt := run.settleCanceledAt(s.nowFn())
	canceledRaw := &os_build.RunSnapshot{
		RunID:             run.plan.RunID,
		JobKey:            run.plan.JobKey,
		ChildSpaceID:      run.plan.ChildSpaceID,
		PlanDigest:        run.plan.PlanDigest,
		WorkspaceRevision: run.plan.WorkspaceRevision,
		Phase:             os_build.PhaseCanceled,
		FailureReason:     reason,
		OutputsVerified:   false,
		Tasks:             tasks,
		TransitionedAt:    canceledAt,
	}
	if rs := run.getRunSpace(); rs != nil && rs.Child != nil && rs.Child.Engine != nil {
		persistCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = persistBuildRunCanceled(persistCtx, rs.Child.Engine, run.runID, s.parentSpaceID, reason, canceledAt)
		if rs.Child.WorldState != nil {
			s.recordCompletedCanceledPackages(persistCtx, rs.Child.WorldState, run, canceledRaw)
		}
		cancel()
	}

	// Publish the terminal CANCELED snapshot, dispose the child worker, and sync parent BuildOperation.
	proj := runSnapshotToProto(run.plan, canceledRaw, run.device.DeviceKey, run.device.WorkerKey, run.clusterKey, run.promoteTargets, run.promotedList(), canceledAt)
	run.publish(proj, canceledRaw)
	run.releaseRunSpace()
	s.markOperationCanceled(run.runID, reason)
	return run.snapshot()
}

// isTerminalRawPhase reports whether an os_build.RunPhase is terminal.
func isTerminalRawPhase(p os_build.RunPhase) bool {
	return p == os_build.PhaseSucceeded ||
		p == os_build.PhaseFailed ||
		p == os_build.PhaseCanceled ||
		p == os_build.PhaseAccessDenied ||
		p == os_build.PhaseWorkerLost ||
		p == os_build.PhaseStale
}

// snapshot returns a cloned copy of the latest BuildRunSnapshot.
func (r *managedRun) snapshot() *BuildRunSnapshot {
	var out *BuildRunSnapshot
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		out = r.latest.CloneVT()
	})
	return out
}

// rawSnapshot returns the latest os_build.RunSnapshot under lock.
func (r *managedRun) rawSnapshot() *os_build.RunSnapshot {
	var out *os_build.RunSnapshot
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		out = r.rawSnap
	})
	return out
}

// recordPromoted records one promoted parent Space target key under lock.
func (r *managedRun) recordPromoted(targetKey string) {
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		r.promotedTargets[targetKey] = struct{}{}
	})
}

// promotedList returns a sorted copy of promoted parent Space target keys.
func (r *managedRun) promotedList() []string {
	var out []string
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		out = make([]string, 0, len(r.promotedTargets))
		for k := range r.promotedTargets {
			out = append(out, k)
		}
	})
	slices.Sort(out)
	return out
}

// validatePromoteTargets validates and deduplicates explicit parent promotion keys.
func validatePromoteTargets(raw []string) ([]string, map[string]struct{}, error) {
	// Reject any host path syntax in pre-authorized promotion targets.
	out := make([]string, 0, len(raw))
	set := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		clean, err := os_space.ValidateObjectKey(item)
		if err != nil {
			return nil, nil, err
		}
		if _, dup := set[clean]; dup {
			continue
		}
		set[clean] = struct{}{}
		out = append(out, clean)
	}
	slices.Sort(out)
	return out, set, nil
}

// findTaskOutputRef locates the published UnixFS output BlockRef for treeName
// on stepName (or across plan.Order when stepName is empty).
func findTaskOutputRef(
	rawSnap *os_build.RunSnapshot,
	plan *os_build.Plan,
	stepName string,
	treeName string,
) (*block.BlockRef, error) {
	// Require a non-empty artifact tree name.
	if treeName == "" {
		return nil, errors.Wrap(os_build.ErrOutputIncomplete, "artifact_name is required")
	}
	if stepName != "" {
		ts := rawSnap.Tasks[stepName]
		if ts == nil {
			return nil, errors.Wrapf(os_build.ErrOutputIncomplete, "step %q not found", stepName)
		}
		ref := ts.OutputRefs[treeName]
		if ref == nil || ref.GetEmpty() {
			return nil, errors.Wrapf(os_build.ErrOutputIncomplete, "step %q has no output %q", stepName, treeName)
		}
		return ref, nil
	}

	// Prefer the primary output step first, then fall back to any step in Plan.Order.
	if ts := rawSnap.Tasks[plan.PrimaryOutputStep]; ts != nil {
		if ref := ts.OutputRefs[treeName]; ref != nil && !ref.GetEmpty() {
			return ref, nil
		}
	}
	for _, name := range plan.Order {
		if ts := rawSnap.Tasks[name]; ts != nil {
			if ref := ts.OutputRefs[treeName]; ref != nil && !ref.GetEmpty() {
				return ref, nil
			}
		}
	}
	if ts := rawSnap.Tasks[handoffStepName]; ts != nil {
		if ref := ts.OutputRefs[treeName]; ref != nil && !ref.GetEmpty() {
			return ref, nil
		}
	}
	return nil, errors.Wrapf(os_build.ErrOutputIncomplete, "output %q not found in run %s", treeName, plan.RunID)
}

// _ enforces SRPC server interface compliance at compile time.
var _ SRPCOSBuildServiceServer = (*Service)(nil)
