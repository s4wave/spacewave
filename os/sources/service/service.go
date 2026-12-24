package os_sources_service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_all "github.com/s4wave/spacewave/os/sources/all"
	os_space "github.com/s4wave/spacewave/os/space"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/sirupsen/logrus"
)

// maxRetainedHandoffs caps the number of terminal handoffs retained in memory;
// older handoffs remain readable and promotable via child-Space reconnect.
const maxRetainedHandoffs = 64

// Service implements SRPCOSSourcesServiceServer for one mounted Space.
type Service struct {
	// le receives structured service logs.
	le *logrus.Entry
	// parentSpaceID is the provider resource ID of this Space.
	parentSpaceID string
	// parentEngineID is the WorldEngine ID of this Space.
	parentEngineID string
	// parentEngine commits SaveWorkspaceOp and PromoteHandoff writes.
	parentEngine world.Engine
	// parentWS reads workspaces, Devices, and pinned source objects.
	parentWS world.WorldState
	// authorizer enforces Space caller binding and writer/owner authority.
	authorizer os_space.Authorizer
	// provisioner creates and reopens isolated disposable child sub-Spaces.
	provisioner SubSpaceProvisioner
	// consent enforces local DevicePolicy approval for Bubblewrap execution.
	consent forge_sandbox.PolicyConsent
	// registry supplies the five os/sources providers.
	registry *os_sources.Registry
	// verifier checks Ed25519 and isolated OpenPGP signatures.
	verifier os_sources.TrustVerifier
	// toolRoot is the server-owned dedicated sandbox toolroot.
	toolRoot *forge_sandbox.SandboxRoot
	// toolRootGuard validates dedicated trusted host toolroot directories.
	toolRootGuard *os_sources.TrustedToolRootGuard
	// stageMode selects StageModeSandbox (default) or StageModeFixtureOnly (test-only).
	stageMode os_sources.StageMode
	// defaultCluster is the default Forge Cluster key inside child sub-Spaces.
	defaultCluster string
	// nowFn returns the current UTC timestamp.
	nowFn func() time.Time
	// newIDFn allocates unique ULIDs for handoff runs.
	newIDFn func() string

	// mtx guards handoffs and handoffOrder.
	mtx sync.Mutex
	// handoffs maps active and recent terminal handoff IDs to their managed state.
	handoffs map[string]*managedHandoff
	// handoffOrder tracks insertion order for bounded terminal eviction.
	handoffOrder []string
	// bgCtx is the lifecycle context for mounted child sub-Spaces.
	bgCtx context.Context
	// bgCancel terminates bgCtx on Close.
	bgCancel context.CancelFunc
}

// NewService constructs a Space-scoped OSSourcesService.
func NewService(opts Options) *Service {
	// Fill logger, clock, and ID generator defaults.
	le := opts.Logger
	if le == nil {
		le = logrus.NewEntry(logrus.New())
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	newIDFn := opts.NewHandoffID
	if newIDFn == nil {
		newIDFn = ulid.NewULID
	}

	// Fill default provider registry and cryptographic trust verifier.
	reg := opts.Registry
	if reg == nil {
		reg, _ = os_sources_all.NewDefaultRegistry()
	}
	verifier := opts.Verifier
	if verifier == nil {
		verifier = os_sources.NewCompositeTrustVerifier()
	}

	// Fill default cluster key and fail-closed production staging mode.
	clusterKey := strings.TrimSpace(opts.DefaultClusterKey)
	if clusterKey == "" {
		clusterKey = defaultClusterKey
	}
	mode := opts.StageMode
	if mode == "" {
		mode = os_sources.StageModeSandbox
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Service{
		le:             le,
		parentSpaceID:  strings.TrimSpace(opts.ParentSpaceID),
		parentEngineID: strings.TrimSpace(opts.ParentEngineID),
		parentEngine:   opts.ParentEngine,
		parentWS:       opts.ParentWorldState,
		authorizer:     opts.Authorizer,
		provisioner:    opts.Provisioner,
		consent:        opts.Consent,
		registry:       reg,
		verifier:       verifier,
		toolRoot:       opts.ToolRoot,
		toolRootGuard:  opts.ToolRootGuard,
		stageMode:      mode,
		defaultCluster: clusterKey,
		nowFn:          nowFn,
		newIDFn:        newIDFn,
		handoffs:       make(map[string]*managedHandoff),
		bgCtx:          bgCtx,
		bgCancel:       bgCancel,
	}
}

// Close releases all mounted disposable child sub-Space handles held by Service.
func (s *Service) Close() {
	// Cancel child lifecycle contexts and snapshot handles outside the mutex.
	s.bgCancel()
	s.mtx.Lock()
	items := make([]*managedHandoff, 0, len(s.handoffs))
	for _, h := range s.handoffs {
		items = append(items, h)
	}
	s.mtx.Unlock()
	for _, h := range items {
		h.releaseChildSpace()
	}
}

// InspectWorkspaceSources returns the saved workspace's board ownership,
// independent base_root and kernel selections, Kconfig visibility, and drafts.
func (s *Service) InspectWorkspaceSources(
	ctx context.Context,
	req *InspectWorkspaceSourcesRequest,
) (*InspectWorkspaceSourcesResponse, error) {
	// Enforce Space caller binding and load the saved workspace from parentWS.
	if err := s.requireCaller(ctx); err != nil {
		return nil, err
	}
	wsKey, ws, err := s.loadSavedWorkspace(ctx, req.GetWorkspaceKey())
	if err != nil {
		return nil, err
	}

	// Derive effective target profile, Kconfig visibility, and non-fatal pre-flight issues.
	var issues []string
	profile, err := DeriveTargetProfile(ws)
	if err != nil {
		issues = append(issues, err.Error())
	} else if _, perr := ValidateWorkspaceProviderPins(ctx, s.parentWS, ws); perr != nil {
		issues = append(issues, perr.Error())
	}
	kernProv, _ := providerKindFromWorkspace(ws.EffectiveKernelProvider())
	kmode := kernelConfigModeToProto(kernelConfigModeFromProto(ws.GetSystemSources().GetKernel().GetKernelConfigMode(), kernProv))
	showKconfig, offerSwitch := kconfigVisibility(kmode)

	// Assemble the typed inspection response with sorted role ownership.
	resp := &InspectWorkspaceSourcesResponse{
		WorkspaceKey:              wsKey,
		WorkspaceRevision:         ws.GetDraftRevision(),
		SourceMode:                ws.GetSourceMode(),
		Board:                     ws.GetBoard(),
		BoardAdapterProvider:      ws.EffectiveBoardAdapterProvider(),
		BoardPreserved:            true,
		BaseRoot:                  effectiveSelection(ws, SourceSlot_SOURCE_SLOT_BASE_ROOT),
		Kernel:                    effectiveSelection(ws, SourceSlot_SOURCE_SLOT_KERNEL),
		KernelConfigMode:          kmode,
		ShowLinuxKconfig:          showKconfig,
		OfferSwitchToSourceKernel: offerSwitch,
		PreservedDrafts:           clonePreservedDrafts(ws.GetSystemSources().GetPreservedDrafts()),
		CompatibilityIssues:       issues,
		LastHandoffDigest:         ws.GetSystemSources().GetLastHandoffDigest(),
		LastHandoffObjectKey:      ws.GetSystemSources().GetLastHandoffObjectKey(),
	}
	if profile != nil {
		resp.OutputOwners = roleOwnersToProto(profile.OutputOwners)
		resp.TargetArch = string(profile.Arch)
		resp.TargetAbi = string(profile.UserspaceABI)
		resp.BootProtocol = string(profile.BootProtocol)
		resp.RequireS4Fs = profile.RequireS4FS
		resp.RequiredDrivers = slices.Clone(profile.RequiredDrivers)
		resp.RequiredFirmware = slices.Clone(profile.RequiredFirmware)
	}
	return resp, nil
}

// PreviewProviderChange verifies candidate Space pins, runs SwitchProvider and
// provider Resolve without mutating the workspace, and returns uncarried-setting
// warnings, locked plan details, Kconfig visibility, and optional comparison.
func (s *Service) PreviewProviderChange(
	ctx context.Context,
	req *PreviewProviderChangeRequest,
) (*PreviewProviderChangeResponse, error) {
	// Enforce Space caller binding and validate request fields.
	if err := s.requireCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil || req.GetCandidate().SizeVT() == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "candidate provider selection is required")
	}
	slotName, err := slotNameFromProto(req.GetSlot())
	if err != nil {
		return nil, err
	}

	// Load the saved workspace, check optional revision freshness, and validate candidate.
	wsKey, ws, err := s.loadSavedWorkspace(ctx, req.GetWorkspaceKey())
	if err != nil {
		return nil, err
	}
	if exp := req.GetExpectedWorkspaceRevision(); exp > 0 && ws.GetDraftRevision() != exp {
		return nil, errors.Wrapf(ErrWorkspaceStale, "workspace %q at rev %d, expected %d", wsKey, ws.GetDraftRevision(), exp)
	}
	cand := req.GetCandidate()
	if err := cand.Validate(); err != nil {
		return nil, err
	}

	// Compute SwitchProvider uncarried settings without silently translating flags.
	candProv, err := providerKindFromWorkspace(cand.GetProvider())
	if err != nil {
		return nil, err
	}
	curDraft := extractDraftState(ws, req.GetSlot())
	nextSettings := extractSelectionSettings(ws, req.GetSlot(), candProv, cand)
	nextKMode := kernelConfigModeFromProto(cand.GetKernelConfigMode(), candProv)
	swRes, err := os_sources.SwitchProvider(curDraft, candProv, nextSettings, nextKMode)
	if err != nil {
		return nil, err
	}

	// Resolve candidate pinned Space inputs via os/sources with cryptographic trust checks.
	profile, err := DeriveTargetProfile(ws)
	if err != nil {
		return nil, err
	}
	ownedRoles := rolesForSlot(req.GetSlot())
	candPlan, warnings, blockers, err := s.resolveCandidatePlan(ctx, ws, profile, req.GetSlot(), candProv, cand, ownedRoles)
	if err != nil {
		return nil, err
	}

	// Determine effective Kconfig visibility after the proposed switch.
	effKMode := effectiveKernelConfigModeAfterPreview(ws, req.GetSlot(), candPlan, nextKMode)
	showKconfig, offerSwitch := kconfigVisibility(effKMode)
	if offerSwitch {
		warnings = append(warnings, "prebuilt kernel disables Linux Kconfig editing; switch kernel to a source build to edit CONFIG_* options")
	}

	// Compute optional baseline-vs-candidate package/service/license comparison.
	var compProto *ProviderComparisonSummary
	if req.GetIncludeBaselineComparison() && candPlan != nil {
		compProto = s.buildPreviewComparison(ctx, ws, profile, req.GetSlot(), ownedRoles, candPlan)
	}
	prevSel := effectiveSelection(ws, req.GetSlot())
	return &PreviewProviderChangeResponse{
		WorkspaceRevision:    ws.GetDraftRevision(),
		Slot:                 req.GetSlot(),
		PreviousProvider:     providerKindToWorkspace(curDraft.Provider),
		CandidateProvider:    cand.GetProvider(),
		BoardAdapterProvider: ws.EffectiveBoardAdapterProvider(),
		BoardPreserved:       true,
		UncarriedSettings:    uncarriedToProto(swRes.Uncarried),
		PreservedPreviousDraft: &os_workspace.PreservedProviderDraft{
			Slot:        slotName,
			Selection:   prevSel,
			SavedAtUnix: s.nowFn().Unix(),
		},
		CandidatePlan:             lockedPlanToProto(candPlan),
		Comparison:                compProto,
		KernelConfigMode:          effKMode,
		ShowLinuxKconfig:          showKconfig,
		OfferSwitchToSourceKernel: offerSwitch,
		Warnings:                  warnings,
		BlockingErrors:            blockers,
	}, nil
}

// ApplyProviderSelection commits a verified base_root or kernel provider
// selection via SaveWorkspaceOp while preserving board ownership, layers,
// Kconfig override fragments, and outgoing provider drafts.
func (s *Service) ApplyProviderSelection(
	ctx context.Context,
	req *ApplyProviderSelectionRequest,
) (*ApplyProviderSelectionResponse, error) {
	// Enforce writer authority, validate request, and load current workspace revision.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	if s.parentEngine == nil {
		return nil, errors.Wrap(ErrWriteDenied, "parent world engine is required")
	}
	if req == nil || req.GetSelection().SizeVT() == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "provider selection is required")
	}
	slotName, err := slotNameFromProto(req.GetSlot())
	if err != nil {
		return nil, err
	}
	wsKey, ws, err := s.loadSavedWorkspace(ctx, req.GetWorkspaceKey())
	if err != nil {
		return nil, err
	}
	if ws.GetDraftRevision() != req.GetExpectedWorkspaceRevision() {
		return nil, fmt.Errorf(
			"%w: %w: workspace %q expected revision %d, actual %d",
			ErrWorkspaceStale,
			os_workspace.ErrRevisionConflict,
			wsKey,
			req.GetExpectedWorkspaceRevision(),
			ws.GetDraftRevision(),
		)
	}

	// Reject any root-only provider attempting to replace the board adapter.
	boardAdapter := ws.EffectiveBoardAdapterProvider()
	if reqBoard := req.GetBoardAdapterProvider(); reqBoard != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
		if !reqBoard.CanSupplyBoardAdapter() {
			return nil, errors.Wrapf(os_workspace.ErrBoardAdapterForbidden, "provider %s", reqBoard.String())
		}
		boardAdapter = reqBoard
	}

	// Build updated workspace preserving board, layers, SkiffOS pins, overrides, and prior draft.
	next := ws.CloneVT()
	if next.SystemSources == nil {
		next.SystemSources = &os_workspace.SystemSourcesConfig{
			BoardAdapterProvider: boardAdapter,
			RequireS4Fs:          true,
		}
	}
	next.SystemSources.BoardAdapterProvider = boardAdapter
	applyProfileOverrides(next.SystemSources, req)
	nextSel := req.GetSelection().CloneVT()
	if req.GetRestorePreservedDraft() {
		if preserved, ok := next.SystemSources.FindPreservedDraft(slotName, nextSel.GetProvider()); ok {
			nextSel = preserved.GetSelection().CloneVT()
		}
	}
	if err := nextSel.Validate(); err != nil {
		return nil, err
	}

	// Compute uncarried settings without silently translating flags.
	curDraft := extractDraftState(ws, req.GetSlot())
	nextProv, err := providerKindFromWorkspace(nextSel.GetProvider())
	if err != nil {
		return nil, err
	}
	nextKMode := kernelConfigModeFromProto(nextSel.GetKernelConfigMode(), nextProv)
	swRes, err := os_sources.SwitchProvider(curDraft, nextProv, extractSelectionSettings(ws, req.GetSlot(), nextProv, nextSel), nextKMode)
	if err != nil {
		return nil, err
	}

	// Preserve the outgoing slot draft verbatim and apply the new selection to next.
	ts := s.nowFn()
	if prevSel := effectiveSelection(ws, req.GetSlot()); prevSel.GetProvider() != nextSel.GetProvider() {
		next.SystemSources.UpsertPreservedDraft(slotName, prevSel, ts.Unix())
	}
	if req.GetSlot() == SourceSlot_SOURCE_SLOT_KERNEL {
		next.SystemSources.Kernel = nextSel
	} else {
		next.SystemSources.BaseRoot = nextSel
	}
	next.SourceMode = os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS
	next.DraftRevision = ws.GetDraftRevision() + 1

	// Verify every pinned Space World source on next before committing SaveWorkspaceOp.
	if _, err := ValidateWorkspaceProviderPins(ctx, s.parentWS, next); err != nil {
		return nil, err
	}
	saveOp := os_workspace.NewSaveWorkspaceOp(wsKey, req.GetExpectedWorkspaceRevision(), next, ts)
	if err := world.ExecTransaction(ctx, s.parentEngine, true, func(ctx context.Context, pws world.WorldState) error {
		_, _, aerr := pws.ApplyWorldOp(ctx, saveOp, s.authorizer.WriterPeerID())
		return aerr
	}); err != nil {
		if errors.Is(err, os_workspace.ErrRevisionConflict) {
			return nil, fmt.Errorf("%w: %w", ErrWorkspaceStale, err)
		}
		return nil, err
	}

	// Return the committed revision, uncarried warnings, preserved drafts, and Kconfig mode.
	effKernProv, _ := providerKindFromWorkspace(next.EffectiveKernelProvider())
	effKMode := kernelConfigModeToProto(kernelConfigModeFromProto(next.GetSystemSources().GetKernel().GetKernelConfigMode(), effKernProv))
	showKconfig, offerSwitch := kconfigVisibility(effKMode)
	return &ApplyProviderSelectionResponse{
		WorkspaceKey:              wsKey,
		WorkspaceRevision:         next.GetDraftRevision(),
		BaseRevisionDigest:        next.CanonicalDigest(),
		BoardPreserved:            true,
		BoardAdapterProvider:      next.EffectiveBoardAdapterProvider(),
		UncarriedSettings:         uncarriedToProto(swRes.Uncarried),
		PreservedDrafts:           clonePreservedDrafts(next.GetSystemSources().GetPreservedDrafts()),
		KernelConfigMode:          effKMode,
		ShowLinuxKconfig:          showKconfig,
		OfferSwitchToSourceKernel: offerSwitch,
	}, nil
}

// StageAndAssembleHandoff provisions an authorized disposable child Space,
// stages all active providers inside Forge Bubblewrap, verifies the unified
// Spacewave OS handoff, and persists HandoffRecord strictly in the child Space.
func (s *Service) StageAndAssembleHandoff(
	ctx context.Context,
	req *StageAndAssembleHandoffRequest,
) (*StageAndAssembleHandoffResponse, error) {
	// Enforce writer authority, validate request keys, and verify approved bwrap Device.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	if req == nil {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "stage request is required")
	}
	if s.provisioner == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "sub-space provisioner is not configured")
	}
	promoteSet, err := validatePromoteTargetKeys(req.GetPromoteTargets())
	if err != nil {
		return nil, err
	}

	// Verify approved Device consent and load the saved workspace with optional staleness check.
	approvedDev, err := os_space.ValidateApprovedDevice(ctx, s.parentWS, req.GetDeviceKey(), s.consent, s.parentSpaceID, s.hostPeerID())
	if err != nil {
		return nil, err
	}
	wsKey, ws, err := s.loadSavedWorkspace(ctx, req.GetWorkspaceKey())
	if err != nil {
		return nil, err
	}
	if exp := req.GetExpectedWorkspaceRevision(); exp > 0 && ws.GetDraftRevision() != exp {
		return nil, errors.Wrapf(ErrWorkspaceStale, "workspace %q at rev %d, expected %d", wsKey, ws.GetDraftRevision(), exp)
	}

	// Fail closed on missing ToolRoot or invalid workspace pins before provisioning child Space.
	if s.stageMode == os_sources.StageModeSandbox && s.toolRoot == nil {
		return nil, errors.Wrap(ErrToolRootRequired, "production staging requires an explicit non-host ToolRoot")
	}
	if _, err := DeriveTargetProfile(ws); err != nil {
		return nil, err
	}
	if _, err := ValidateWorkspaceProviderPins(ctx, s.parentWS, ws); err != nil {
		return nil, err
	}

	// Verify optional board role archive inputs strictly from parentWS before creating child Space.
	boardArchives, err := loadBoardRoleArchives(ctx, s.parentWS, req.GetBoardRoleInputs())
	if err != nil {
		return nil, err
	}
	handoffID := s.newIDFn()
	clusterKey := firstNonEmptyString(req.GetClusterKey(), s.defaultCluster)
	childSpace, err := s.provisioner.CreateSourceSpace(ctx, CreateSourceSpaceRequest{
		LifecycleCtx:  s.bgCtx,
		HandoffID:     handoffID,
		ParentSpaceID: s.parentSpaceID,
		ClusterKey:    clusterKey,
		Device:        approvedDev,
		Sender:        s.authorizer.WriterPeerID(),
	})
	if err != nil {
		return nil, err
	}

	// Register managed handoff and broadcast initial HANDOFF_PHASE_STAGING snapshot.
	ts := s.nowFn()
	stagingSnap := &HandoffSnapshot{
		HandoffId:            handoffID,
		WorkspaceKey:         wsKey,
		WorkspaceRevision:    ws.GetDraftRevision(),
		ParentSpaceId:        s.parentSpaceID,
		ChildSpaceId:         childSpace.ChildSpaceID,
		DeviceKey:            approvedDev.DeviceKey,
		WorkerKey:            approvedDev.WorkerKey,
		ClusterKey:           childSpace.ClusterKey,
		Phase:                HandoffPhase_HANDOFF_PHASE_STAGING,
		Verified:             false,
		Board:                ws.GetBoard(),
		BoardAdapterProvider: ws.EffectiveBoardAdapterProvider(),
		UpdatedAt:            timestamppb.New(ts),
	}
	mh := &managedHandoff{
		handoffID:      handoffID,
		workspaceKey:   wsKey,
		childSpace:     childSpace,
		promoteAllowed: promoteSet,
		latest:         stagingSnap,
	}
	s.storeManagedHandoff(mh)
	mh.publish(stagingSnap, nil, nil)

	// Stage and assemble inside the disposable child Space via AssembleForBuildRun.
	peerID := firstNonEmptyString(childSpace.WorkerPeerID, approvedDev.DevicePeerID)
	placement := &forge_worker.Placement{
		WorkerObjectKey: approvedDev.WorkerKey,
		PeerId:          peerID,
	}
	manifest, err := AssembleForBuildRun(ctx, AssembleForBuildRunRequest{
		ParentSpaceID:     s.parentSpaceID,
		ParentWS:          s.parentWS,
		Workspace:         ws,
		ChildEngine:       childSpace.Engine,
		ChildWS:           childSpace.WorldState,
		ChildClusterKey:   childSpace.ClusterKey,
		Sender:            childSpace.Sender,
		Placement:         placement,
		ToolRoot:          s.toolRoot,
		ToolRootGuard:     s.toolRootGuard,
		SandboxRunner:     childSpace.SandboxRunner,
		StageMode:         s.stageMode,
		BoardRoleArchives: boardArchives,
		Registry:          s.registry,
		Verifier:          s.verifier,
		Now:               ts,
	})
	if err != nil {
		s.failStagedHandoff(ctx, mh, childSpace.Engine, stagingSnap, promoteSet, true, err)
		return nil, err
	}

	// Re-check workspace revision freshness before publishing HANDOFF_PHASE_ASSEMBLED.
	if _, latestWS, rerr := s.loadSavedWorkspace(ctx, wsKey); rerr != nil {
		s.failStagedHandoff(ctx, mh, childSpace.Engine, stagingSnap, promoteSet, true, rerr)
		return nil, rerr
	} else if latestWS.GetDraftRevision() != ws.GetDraftRevision() {
		staleErr := errors.Wrapf(
			ErrWorkspaceStale,
			"workspace %q drifted from rev %d to %d during staging",
			wsKey,
			ws.GetDraftRevision(),
			latestWS.GetDraftRevision(),
		)
		s.failStagedHandoff(ctx, mh, childSpace.Engine, stagingSnap, promoteSet, true, staleErr)
		return nil, staleErr
	}

	// Publish verified HANDOFF_PHASE_ASSEMBLED snapshot and persist HandoffRecord in child Space.
	finalSnap, owners := handoffManifestToSnapshot(
		handoffID,
		wsKey,
		ws.GetDraftRevision(),
		s.parentSpaceID,
		childSpace.ChildSpaceID,
		approvedDev.DeviceKey,
		approvedDev.WorkerKey,
		childSpace.ClusterKey,
		ws.EffectiveBoardAdapterProvider(),
		manifest,
		nil,
		s.nowFn(),
	)
	if err := storeHandoffRecord(ctx, childSpace.Engine, &HandoffRecord{
		Snapshot:       finalSnap,
		FileOwners:     owners,
		PromoteTargets: slices.Sorted(maps.Keys(promoteSet)),
	}); err != nil {
		persistErr := errors.Wrap(err, "persist child space handoff record")
		s.failStagedHandoff(ctx, mh, childSpace.Engine, stagingSnap, promoteSet, false, persistErr)
		return nil, persistErr
	}
	mh.publish(finalSnap, manifest, owners)
	mh.releaseChildSpace()
	s.pruneHandoffs()
	return &StageAndAssembleHandoffResponse{Snapshot: finalSnap.CloneVT()}, nil
}

// WatchHandoff streams live and terminal HandoffSnapshot transitions via
// broadcast.Broadcast without polling, supporting child-Space reconnect.
func (s *Service) WatchHandoff(
	req *WatchHandoffRequest,
	strm SRPCOSSourcesService_WatchHandoffStream,
) error {
	// Enforce Space caller binding and validate handoff identity.
	ctx := strm.Context()
	if err := s.requireCaller(ctx); err != nil {
		return err
	}
	handoffID := strings.TrimSpace(req.GetHandoffId())
	if handoffID == "" {
		return errors.Wrap(ErrHandoffNotFound, "handoff_id is required")
	}
	mh, ok := s.getHandoff(handoffID)
	if !ok {
		return s.watchReconnectedHandoff(ctx, handoffID, req.GetChildSpaceId(), strm)
	}
	if reqChildID := strings.TrimSpace(req.GetChildSpaceId()); reqChildID != "" {
		if snap := mh.snapshot(); snap != nil && reqChildID != strings.TrimSpace(snap.GetChildSpaceId()) {
			return errors.Wrapf(ErrAccessDenied, "handoff %q child Space mismatch", handoffID)
		}
	}

	// Stream initial snapshot and subsequent broadcast updates until terminal or cancel.
	var lastSent *HandoffSnapshot
	for {
		var snap *HandoffSnapshot
		var waitCh <-chan struct{}
		mh.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			snap = mh.latest.CloneVT()
			waitCh = getWaitCh()
		})
		if snap != nil && (lastSent == nil || !snap.EqualVT(lastSent)) {
			if err := strm.Send(snap); err != nil {
				return err
			}
			lastSent = snap
			if isTerminalHandoffPhase(snap.GetPhase()) {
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

// InspectHandoff retrieves the verified snapshot and optional sorted file
// ownership table from memory or via disposable child-Space reconnect.
func (s *Service) InspectHandoff(
	ctx context.Context,
	req *InspectHandoffRequest,
) (*InspectHandoffResponse, error) {
	// Enforce Space caller binding and locate the handoff record.
	if err := s.requireCaller(ctx); err != nil {
		return nil, err
	}
	handoffID := strings.TrimSpace(req.GetHandoffId())
	if handoffID == "" {
		return nil, errors.Wrap(ErrHandoffNotFound, "handoff_id is required")
	}
	if mh, ok := s.getHandoff(handoffID); ok {
		snap := mh.snapshot()
		if reqChildID := strings.TrimSpace(req.GetChildSpaceId()); reqChildID != "" &&
			snap != nil && reqChildID != strings.TrimSpace(snap.GetChildSpaceId()) {
			return nil, errors.Wrapf(ErrAccessDenied, "handoff %q child Space mismatch", handoffID)
		}
		resp := &InspectHandoffResponse{Snapshot: snap}
		if req.GetIncludeFileOwners() {
			_, owners := mh.manifestAndOwners()
			resp.FileOwners = owners
		}
		return resp, nil
	}

	// Reconnect directly to the disposable child Space World when not in memory.
	rec, err := s.loadReconnectedRecord(ctx, handoffID, req.GetChildSpaceId())
	if err != nil {
		return nil, err
	}
	resp := &InspectHandoffResponse{Snapshot: rec.GetSnapshot().CloneVT()}
	if req.GetIncludeFileOwners() {
		resp.FileOwners = make([]*FileOwnershipSummary, 0, len(rec.GetFileOwners()))
		for _, fo := range rec.GetFileOwners() {
			resp.FileOwners = append(resp.FileOwners, fo.CloneVT())
		}
	}
	return resp, nil
}

// PromoteHandoff copies verified immutable UnixFS role trees from the
// disposable child Space into explicitly pre-authorized parent Space keys.
func (s *Service) PromoteHandoff(
	ctx context.Context,
	req *PromoteHandoffRequest,
) (*PromoteHandoffResponse, error) {
	// Enforce writer authority and validate handoff ID and target keys.
	if err := s.requireWriter(ctx); err != nil {
		return nil, err
	}
	if s.parentEngine == nil {
		return nil, errors.Wrap(ErrWriteDenied, "parent world engine is required for promotion")
	}
	if req == nil || strings.TrimSpace(req.GetHandoffId()) == "" {
		return nil, errors.Wrap(ErrHandoffNotFound, "handoff_id is required")
	}
	if len(req.GetRoleTargets()) == 0 {
		return nil, errors.Wrap(ErrPromoteDenied, "at least one role target is required")
	}

	// Resolve verified assembled handoff state (in memory or via child-Space reconnect).
	mh, ok := s.getHandoff(req.GetHandoffId())
	var snap *HandoffSnapshot
	var childWS world.WorldState
	var releaseChild func()
	var promoteAllowed map[string]struct{}
	if ok {
		snap = mh.snapshot()
		if reqChildID := strings.TrimSpace(req.GetChildSpaceId()); reqChildID != "" &&
			snap != nil && reqChildID != strings.TrimSpace(snap.GetChildSpaceId()) {
			return nil, errors.Wrapf(ErrAccessDenied, "handoff %q child Space mismatch", req.GetHandoffId())
		}
		childWS = mh.childWorldState()
		promoteAllowed = mh.promoteAllowed
		if snap != nil && snap.GetPhase() == HandoffPhase_HANDOFF_PHASE_ASSEMBLED && snap.GetVerified() && childWS == nil {
			rec, openedWS, rel, rerr := s.openReconnectedRecord(ctx, snap.GetHandoffId(), snap.GetChildSpaceId())
			if rerr != nil {
				return nil, rerr
			}
			releaseChild = rel
			defer releaseChild()
			recSnap := rec.GetSnapshot()
			if recSnap.GetPhase() != HandoffPhase_HANDOFF_PHASE_ASSEMBLED ||
				!recSnap.GetVerified() ||
				recSnap.GetManifestDigest() != snap.GetManifestDigest() {
				return nil, errors.Wrap(ErrPromoteDenied, "reconnected handoff record does not match verified assembled manifest")
			}
			childWS = openedWS
		}
	} else {
		rec, openedWS, rel, rerr := s.openReconnectedRecord(ctx, req.GetHandoffId(), req.GetChildSpaceId())
		if rerr != nil {
			return nil, rerr
		}
		releaseChild = rel
		defer releaseChild()
		snap = rec.GetSnapshot().CloneVT()
		childWS = openedWS
		promoteAllowed = make(map[string]struct{}, len(rec.GetPromoteTargets()))
		for _, k := range rec.GetPromoteTargets() {
			promoteAllowed[k] = struct{}{}
		}
	}
	if snap == nil || snap.GetPhase() != HandoffPhase_HANDOFF_PHASE_ASSEMBLED || !snap.GetVerified() || childWS == nil {
		return nil, errors.Wrap(ErrPromoteDenied, "cannot promote handoff before verified terminal assembly")
	}

	// Authorize every requested target key and verify each role exists in the handoff.
	roleByProto := make(map[OutputRole]*StagedRoleSummary, len(snap.GetRoles()))
	for _, r := range snap.GetRoles() {
		roleByProto[r.GetRole()] = r
	}
	for _, rt := range req.GetRoleTargets() {
		targetKey, kerr := os_space.ValidateObjectKey(rt.GetTargetObjectKey())
		if kerr != nil {
			return nil, kerr
		}
		if _, allowed := promoteAllowed[targetKey]; !allowed {
			return nil, errors.Wrapf(ErrPromoteDenied, "target key %q was not pre-authorized in promote_targets", targetKey)
		}
		if _, exists := roleByProto[rt.GetRole()]; !exists {
			return nil, errors.Wrapf(ErrPromoteDenied, "role %s not present in assembled handoff", rt.GetRole().String())
		}
	}

	// Promote each authorized role tree from the child Space into parentEngine.
	ts := s.nowFn()
	results := make([]*PromotedRoleResult, 0, len(req.GetRoleTargets()))
	promotedSet := make(map[string]struct{}, len(snap.GetPromotedTargets())+len(req.GetRoleTargets()))
	for _, k := range snap.GetPromotedTargets() {
		promotedSet[k] = struct{}{}
	}
	var firstTargetKey string
	for _, rt := range req.GetRoleTargets() {
		targetKey, _ := os_space.ValidateObjectKey(rt.GetTargetObjectKey())
		roleSummary := roleByProto[rt.GetRole()]
		ref, perr := promoteRoleTreeToParent(
			ctx,
			childWS,
			roleSummary.GetUnixfsObjectKey(),
			roleSummary.GetUnixfsRootRef(),
			s.parentEngine,
			targetKey,
			ts,
		)
		if perr != nil {
			return nil, perr
		}
		if mh != nil {
			mh.recordPromoted(targetKey)
		} else {
			promotedSet[targetKey] = struct{}{}
		}
		if firstTargetKey == "" {
			firstTargetKey = targetKey
		}
		results = append(results, &PromotedRoleResult{
			Role:            rt.GetRole(),
			TargetObjectKey: targetKey,
			RootRef:         ref.MarshalString(),
			ManifestDigest:  roleSummary.GetManifestDigest(),
		})
	}

	// Optionally record last_handoff_digest and last_handoff_object_key on the workspace.
	var newWSRev uint64
	if updRev := req.GetUpdateWorkspaceRevision(); updRev > 0 {
		wsKey, ws, werr := s.loadSavedWorkspace(ctx, snap.GetWorkspaceKey())
		if werr != nil {
			return nil, werr
		}
		next := ws.CloneVT()
		if next.SystemSources == nil {
			next.SystemSources = &os_workspace.SystemSourcesConfig{
				BoardAdapterProvider: ws.EffectiveBoardAdapterProvider(),
			}
		}
		next.SystemSources.LastHandoffDigest = snap.GetManifestDigest()
		next.SystemSources.LastHandoffObjectKey = firstTargetKey
		next.DraftRevision = updRev + 1
		saveOp := os_workspace.NewSaveWorkspaceOp(wsKey, updRev, next, ts)
		if err := world.ExecTransaction(ctx, s.parentEngine, true, func(ctx context.Context, pws world.WorldState) error {
			_, _, aerr := pws.ApplyWorldOp(ctx, saveOp, s.authorizer.WriterPeerID())
			return aerr
		}); err != nil {
			if errors.Is(err, os_workspace.ErrRevisionConflict) {
				return nil, fmt.Errorf("%w: %w", ErrWorkspaceStale, err)
			}
			return nil, err
		}
		newWSRev = next.GetDraftRevision()
	}
	outSnap := snap
	if mh != nil {
		outSnap = mh.snapshot()
	} else {
		outSnap.PromotedTargets = slices.Sorted(maps.Keys(promotedSet))
	}
	return &PromoteHandoffResponse{
		HandoffId:         snap.GetHandoffId(),
		ManifestDigest:    snap.GetManifestDigest(),
		PromotedRoles:     results,
		Snapshot:          outSnap,
		WorkspaceRevision: newWSRev,
	}, nil
}

// requireCaller enforces SpaceResource caller binding and fails closed when
// no Authorizer is configured.
func (s *Service) requireCaller(ctx context.Context) error {
	if s.authorizer == nil {
		return errors.Wrap(ErrAccessDenied, "space authorizer is not configured")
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

// requireWriter enforces Space caller binding and writer/owner role authority,
// failing closed when no Authorizer is configured.
func (s *Service) requireWriter(ctx context.Context) error {
	if s.authorizer == nil {
		return errors.Wrap(ErrWriteDenied, "space authorizer is not configured")
	}
	if err := s.authorizer.CheckCaller(ctx); err != nil {
		return errors.Wrap(ErrAccessDenied, err.Error())
	}
	if err := s.authorizer.CheckWriter(ctx); err != nil {
		return errors.Wrap(ErrWriteDenied, err.Error())
	}
	return nil
}

// loadSavedWorkspace validates wsKey and reads SkiffOSWorkspace from parentWS.
func (s *Service) loadSavedWorkspace(
	ctx context.Context,
	rawKey string,
) (string, *os_workspace.SkiffOSWorkspace, error) {
	// Reject host paths and look up the saved os/workspace object in parentWS.
	wsKey, err := os_space.ValidateObjectKey(rawKey)
	if err != nil {
		return "", nil, err
	}
	if s.parentWS == nil {
		return "", nil, errors.Wrap(ErrSourceNotFound, "parent world state is not configured")
	}
	ws, exists, err := os_workspace.ReadWorkspace(ctx, s.parentWS, wsKey)
	if err != nil {
		return "", nil, errors.Wrapf(err, "read workspace %q", wsKey)
	}
	if !exists || ws == nil {
		return "", nil, errors.Wrapf(ErrSourceNotFound, "workspace %q", wsKey)
	}
	return wsKey, ws, nil
}

// storeManagedHandoff registers mh in memory and evicts the oldest terminal
// handoffs when s.handoffs exceeds maxRetainedHandoffs.
func (s *Service) storeManagedHandoff(mh *managedHandoff) {
	// Record mh under mutex and release any evicted child Spaces outside the lock.
	s.mtx.Lock()
	s.handoffs[mh.handoffID] = mh
	s.handoffOrder = append(s.handoffOrder, mh.handoffID)
	evicted := s.pruneHandoffsLocked()
	s.mtx.Unlock()
	for _, old := range evicted {
		old.releaseChildSpace()
	}
}

// pruneHandoffs evicts the oldest terminal handoffs exceeding maxRetainedHandoffs.
func (s *Service) pruneHandoffs() {
	s.mtx.Lock()
	evicted := s.pruneHandoffsLocked()
	s.mtx.Unlock()
	for _, old := range evicted {
		old.releaseChildSpace()
	}
}

// pruneHandoffsLocked removes the oldest terminal handoffs from s.handoffs
// while len(s.handoffs) > maxRetainedHandoffs. Caller must hold s.mtx.
func (s *Service) pruneHandoffsLocked() []*managedHandoff {
	// Skip scanning when within the retention cap.
	if len(s.handoffs) <= maxRetainedHandoffs {
		return nil
	}
	var evicted []*managedHandoff
	kept := make([]string, 0, len(s.handoffOrder))
	for _, id := range s.handoffOrder {
		h, ok := s.handoffs[id]
		if !ok {
			continue
		}
		if len(s.handoffs) > maxRetainedHandoffs {
			snap := h.snapshot()
			if snap != nil && isTerminalHandoffPhase(snap.GetPhase()) {
				delete(s.handoffs, id)
				evicted = append(evicted, h)
				continue
			}
		}
		kept = append(kept, id)
	}
	s.handoffOrder = kept
	return evicted
}

// getHandoff looks up an active or recent handoff by ID under mutex.
func (s *Service) getHandoff(id string) (*managedHandoff, bool) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	mh, ok := s.handoffs[strings.TrimSpace(id)]
	return mh, ok
}

// watchReconnectedHandoff mounts childSpaceID read-only and streams its HandoffRecord snapshot.
func (s *Service) watchReconnectedHandoff(
	ctx context.Context,
	handoffID string,
	childSpaceID string,
	strm SRPCOSSourcesService_WatchHandoffStream,
) error {
	rec, err := s.loadReconnectedRecord(ctx, handoffID, childSpaceID)
	if err != nil {
		return err
	}
	return strm.Send(rec.GetSnapshot().CloneVT())
}

// failStagedHandoff publishes a terminal failure snapshot to unblock watchers,
// optionally persists it to childEngine, and promptly releases the child Space.
func (s *Service) failStagedHandoff(
	ctx context.Context,
	mh *managedHandoff,
	childEngine world.Engine,
	stagingSnap *HandoffSnapshot,
	promoteSet map[string]struct{},
	persistRecord bool,
	cause error,
) {
	// Publish terminal failure snapshot first so WatchHandoff unblocks immediately.
	failSnap := buildFailureSnapshot(stagingSnap, cause, s.nowFn())
	mh.publish(failSnap, nil, nil)
	if persistRecord && childEngine != nil {
		_ = storeHandoffRecord(ctx, childEngine, &HandoffRecord{
			Snapshot:       failSnap,
			PromoteTargets: slices.Sorted(maps.Keys(promoteSet)),
		})
	}
	mh.releaseChildSpace()
	s.pruneHandoffs()
}

// loadReconnectedRecord mounts childSpaceID via Provisioner, verifies Space
// ownership, reads HandoffRecord, and immediately releases the mount.
func (s *Service) loadReconnectedRecord(
	ctx context.Context,
	handoffID string,
	childSpaceID string,
) (*HandoffRecord, error) {
	rec, _, release, err := s.openReconnectedRecord(ctx, handoffID, childSpaceID)
	if err != nil {
		return nil, err
	}
	release()
	return rec, nil
}

// openReconnectedRecord mounts childSpaceID, reads HandoffRecord, and enforces
// strict parent Space and handoff ID ownership before returning childWS.
func (s *Service) openReconnectedRecord(
	ctx context.Context,
	handoffID string,
	childSpaceID string,
) (*HandoffRecord, world.WorldState, func(), error) {
	// Fail closed when parent Space identity, provisioner, or child Space ID is missing.
	parentID := strings.TrimSpace(s.parentSpaceID)
	if parentID == "" {
		return nil, nil, nil, errors.Wrap(ErrAccessDenied, "parent Space ID is required for handoff reconnect")
	}
	cleanHandoffID := strings.TrimSpace(handoffID)
	cleanChildID := strings.TrimSpace(childSpaceID)
	if s.provisioner == nil || cleanChildID == "" || cleanHandoffID == "" {
		return nil, nil, nil, errors.Wrapf(ErrHandoffNotFound, "handoff %q", handoffID)
	}
	if cleanChildID == parentID {
		return nil, nil, nil, errors.Wrapf(ErrAccessDenied, "child_space_id %q cannot target parent space", cleanChildID)
	}

	// Mount childSpaceID and verify the persisted record belongs strictly to this parent Space.
	childWS, release, err := s.provisioner.OpenSourceSpace(ctx, cleanChildID)
	if err != nil {
		return nil, nil, nil, err
	}
	rec, err := readHandoffRecord(ctx, childWS, cleanHandoffID)
	if err != nil {
		release()
		return nil, nil, nil, err
	}

	// Enforce strict parent Space, handoff ID, and child Space ownership.
	snap := rec.GetSnapshot()
	if snap.SizeVT() == 0 || strings.TrimSpace(snap.GetParentSpaceId()) != parentID {
		release()
		return nil, nil, nil, errors.Wrapf(ErrAccessDenied, "handoff %q does not belong to Space %q", cleanHandoffID, parentID)
	}
	if strings.TrimSpace(snap.GetHandoffId()) != cleanHandoffID {
		release()
		return nil, nil, nil, errors.Wrapf(ErrHandoffNotFound, "handoff %q identity mismatch", cleanHandoffID)
	}
	if recChildID := strings.TrimSpace(snap.GetChildSpaceId()); recChildID != "" && recChildID != cleanChildID {
		release()
		return nil, nil, nil, errors.Wrapf(ErrAccessDenied, "handoff %q child Space mismatch", cleanHandoffID)
	}
	return rec, childWS, release, nil
}

// resolveCandidatePlan resolves a candidate provider selection for PreviewProviderChange
// and evaluates compatibility warnings and blockers before any staging begins.
func (s *Service) resolveCandidatePlan(
	ctx context.Context,
	ws *os_workspace.SkiffOSWorkspace,
	profile *os_sources.TargetProfile,
	slot SourceSlot,
	candProv os_sources.ProviderKind,
	cand *os_workspace.ProviderSourceSelection,
	ownedRoles []os_sources.OutputRole,
) (*os_sources.LockedPlan, []string, []string, error) {
	// Load pinned candidate configs strictly from parentWS and call Provider.Resolve.
	prov, err := s.registry.Get(candProv)
	if err != nil {
		return nil, nil, nil, err
	}
	cfgs, err := loadProviderConfigs(ctx, s.parentWS, ws, profile, candProv, cand, ownedRoles, nil, s.toolRoot)
	if err != nil {
		return nil, nil, nil, err
	}
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   profile.EntryLevel,
		Profile:      profile,
		OwnedOutputs: ownedRoles,
		Verifier:     s.verifier,
		Now:          s.nowFn(),
		Config:       cfgs.resolveConfig,
	})
	if err != nil {
		return nil, nil, nil, err
	}

	// Check pre-flight target compatibility warnings and blockers (such as s4fs on kernel slot).
	var warnings, blockers []string
	if slot == SourceSlot_SOURCE_SLOT_KERNEL && profile.RequireS4FS {
		if len(plan.PublishedKernelConfig) > 0 {
			val := strings.TrimSpace(plan.PublishedKernelConfig["CONFIG_S4FS"])
			if val != "y" && val != "m" {
				blockers = append(blockers, "selected kernel lacks CONFIG_S4FS=y/m required by Spacewave OS; switch to a compatible source kernel")
			}
		} else if plan.KernelConfigMode != os_sources.KernelConfigModeSourceKconfig {
			warnings = append(warnings, "prebuilt kernel does not publish CONFIG_S4FS in metadata; s4fs driver will be verified during Forge staging")
		}
	}
	return plan, warnings, blockers, nil
}

// buildPreviewComparison resolves the current baseline provider (when pinned)
// and computes a deterministic ProviderComparisonSummary against candPlan.
func (s *Service) buildPreviewComparison(
	ctx context.Context,
	ws *os_workspace.SkiffOSWorkspace,
	profile *os_sources.TargetProfile,
	slot SourceSlot,
	ownedRoles []os_sources.OutputRole,
	candPlan *os_sources.LockedPlan,
) *ProviderComparisonSummary {
	// Look up the current baseline provider for slot and load its Space inputs.
	baseSel := effectiveSelection(ws, slot)
	baseProvKind, err := providerKindFromWorkspace(baseSel.GetProvider())
	if err != nil {
		return nil
	}
	baseProv, err := s.registry.Get(baseProvKind)
	if err != nil {
		return nil
	}
	baseCfgs, err := loadProviderConfigs(ctx, s.parentWS, ws, profile, baseProvKind, baseSel, ownedRoles, nil, s.toolRoot)
	if err != nil {
		return nil
	}

	// Resolve the baseline LockedPlan for comparison against candPlan.
	basePlan, err := baseProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   profile.EntryLevel,
		Profile:      profile,
		OwnedOutputs: ownedRoles,
		Verifier:     s.verifier,
		Now:          s.nowFn(),
		Config:       baseCfgs.resolveConfig,
	})
	if err != nil {
		return nil
	}

	// Build synthetic StagedOutput views from LockedPlan package/license metadata for CompareOutputs.
	role := ownedRoles[0]
	leftOut := lockedPlanToCompareView(basePlan, role)
	rightOut := lockedPlanToCompareView(candPlan, role)
	return comparisonToProto(os_sources.CompareOutputs(leftOut, rightOut))
}

// lockedPlanToCompareView projects LockedPlan package, size, license, and
// Kconfig metadata into a StagedOutput view for preview CompareOutputs.
func lockedPlanToCompareView(plan *os_sources.LockedPlan, role os_sources.OutputRole) *os_sources.StagedOutput {
	var totalBytes int64
	licenses := make([]os_sources.LicenseRecord, 0, len(plan.Packages))
	for _, p := range plan.Packages {
		totalBytes += p.InstalledSize
		if p.License != "" {
			licenses = append(licenses, os_sources.LicenseRecord{
				Package:    p.Name,
				Version:    p.Version,
				Expression: p.License,
			})
		}
	}
	return &os_sources.StagedOutput{
		Provider:         plan.Provider,
		Role:             role,
		TotalBytes:       totalBytes,
		FileCount:        len(plan.Packages),
		KernelConfigMode: plan.KernelConfigMode,
		Packages:         plan.Packages,
		Licenses:         licenses,
	}
}

// effectiveSelection returns the effective ProviderSourceSelection for slot on ws.
func effectiveSelection(ws *os_workspace.SkiffOSWorkspace, slot SourceSlot) *os_workspace.ProviderSourceSelection {
	// Resolve kernel selection when slot is SOURCE_SLOT_KERNEL.
	if slot == SourceSlot_SOURCE_SLOT_KERNEL {
		if sel := ws.GetSystemSources().GetKernel(); sel.GetProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
			return sel.CloneVT()
		}
		return &os_workspace.ProviderSourceSelection{
			Provider:         ws.EffectiveKernelProvider(),
			KernelConfigMode: os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_SOURCE_KCONFIG,
		}
	}

	// Resolve base_root selection otherwise.
	if sel := ws.GetSystemSources().GetBaseRoot(); sel.GetProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN {
		return sel.CloneVT()
	}
	return &os_workspace.ProviderSourceSelection{
		Provider: ws.EffectiveBaseRootProvider(),
	}
}

// rolesForSlot returns the OutputRoles governed by SourceSlot.
func rolesForSlot(slot SourceSlot) []os_sources.OutputRole {
	if slot == SourceSlot_SOURCE_SLOT_KERNEL {
		return []os_sources.OutputRole{os_sources.OutputRoleKernel, os_sources.OutputRoleModules}
	}
	return []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}
}

// effectiveKernelConfigModeAfterPreview returns the effective kernel config
// mode after applying a previewed slot change.
func effectiveKernelConfigModeAfterPreview(
	ws *os_workspace.SkiffOSWorkspace,
	slot SourceSlot,
	candPlan *os_sources.LockedPlan,
	nextKMode os_sources.KernelConfigMode,
) os_workspace.KernelConfigMode {
	if slot == SourceSlot_SOURCE_SLOT_KERNEL {
		if candPlan != nil && candPlan.KernelConfigMode != "" {
			return kernelConfigModeToProto(candPlan.KernelConfigMode)
		}
		return kernelConfigModeToProto(nextKMode)
	}
	effKernProv, _ := providerKindFromWorkspace(ws.EffectiveKernelProvider())
	return kernelConfigModeToProto(kernelConfigModeFromProto(ws.GetSystemSources().GetKernel().GetKernelConfigMode(), effKernProv))
}

// applyProfileOverrides updates optional target profile fields on cfg from req.
func applyProfileOverrides(cfg *os_workspace.SystemSourcesConfig, req *ApplyProviderSelectionRequest) {
	// Update target architecture, ABI, and boot protocol when provided.
	if a := strings.TrimSpace(req.GetTargetArch()); a != "" {
		cfg.TargetArch = a
	}
	if u := strings.TrimSpace(req.GetTargetAbi()); u != "" {
		cfg.TargetAbi = u
	}
	if bp := strings.TrimSpace(req.GetBootProtocol()); bp != "" {
		cfg.BootProtocol = bp
	}

	// Update s4fs requirement, required drivers, and firmware when provided.
	if req.GetSetRequireS4Fs() {
		cfg.RequireS4Fs = req.GetRequireS4Fs()
	}
	if len(req.GetRequiredDrivers()) > 0 {
		cfg.RequiredDrivers = slices.Clone(req.GetRequiredDrivers())
	}
	if len(req.GetRequiredFirmware()) > 0 {
		cfg.RequiredFirmware = slices.Clone(req.GetRequiredFirmware())
	}
}

// clonePreservedDrafts returns a deep-cloned slice of PreservedProviderDraft entries.
func clonePreservedDrafts(drafts []*os_workspace.PreservedProviderDraft) []*os_workspace.PreservedProviderDraft {
	out := make([]*os_workspace.PreservedProviderDraft, 0, len(drafts))
	for _, d := range drafts {
		if d != nil {
			out = append(out, d.CloneVT())
		}
	}
	return out
}

// validatePromoteTargetKeys validates every pre-authorized parent Space promotion key.
func validatePromoteTargetKeys(rawKeys []string) (map[string]struct{}, error) {
	set := make(map[string]struct{}, len(rawKeys))
	for _, raw := range rawKeys {
		clean, err := os_space.ValidateObjectKey(raw)
		if err != nil {
			return nil, errors.Wrap(err, "promote_targets")
		}
		set[clean] = struct{}{}
	}
	return set, nil
}

// loadBoardRoleArchives verifies and loads pinned Space tar archives for
// caller-supplied board_role_inputs without touching host paths.
func loadBoardRoleArchives(
	ctx context.Context,
	parentWS world.WorldState,
	inputs []*RoleArchiveInput,
) (map[os_sources.OutputRole][]byte, error) {
	// Return early when no external board role archives were provided.
	if len(inputs) == 0 {
		return nil, nil
	}

	// Verify each pinned Space role archive input and read its tar payload.
	out := make(map[os_sources.OutputRole][]byte, len(inputs))
	for _, item := range inputs {
		role, err := outputRoleFromProto(item.GetRole())
		if err != nil {
			return nil, err
		}
		src, err := VerifyPinnedSpaceInput(ctx, parentWS, item.GetInput())
		if err != nil {
			return nil, errors.Wrapf(err, "board_role_inputs[%s]", role)
		}
		files, err := ReadPinnedSourceFiles(ctx, parentWS, src)
		if err != nil {
			return nil, errors.Wrapf(err, "read board_role_inputs[%s]", role)
		}
		var data []byte
		if len(files) == 1 {
			for _, v := range files {
				data = v
			}
		} else {
			data = firstNonEmpty(files[string(role)+".tar"], files["roles/"+string(role)+".tar"])
		}
		if len(data) == 0 {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board_role_inputs[%s] contains no tar payload", role)
		}
		out[role] = data
	}
	return out, nil
}

// buildFailureSnapshot maps a staging or compatibility error into a terminal
// fail-closed HandoffSnapshot with verified=false.
func buildFailureSnapshot(base *HandoffSnapshot, err error, ts time.Time) *HandoffSnapshot {
	// Classify compatibility, access-denied, stale, and generic staging errors.
	snap := base.CloneVT()
	snap.Verified = false
	snap.UpdatedAt = timestamppb.New(ts)
	msg := err.Error()
	switch {
	case errors.Is(err, ErrWorkspaceStale):
		snap.Phase = HandoffPhase_HANDOFF_PHASE_STALE
		snap.Outcome = &HandoffSnapshot_Stale{Stale: &HandoffOutcomeStale{Reason: msg}}
	case errors.Is(err, ErrAccessDenied) || errors.Is(err, ErrWriteDenied) || errors.Is(err, ErrDeviceNotApproved) ||
		errors.Is(err, os_sources.ErrHostRootForbidden):
		snap.Phase = HandoffPhase_HANDOFF_PHASE_ACCESS_DENIED
		snap.Outcome = &HandoffSnapshot_AccessDenied{AccessDenied: &HandoffOutcomeAccessDenied{Reason: msg, DeniedSubject: "sandbox_or_device"}}
	case errors.Is(err, os_sources.ErrArchMismatch) || errors.Is(err, os_sources.ErrABIMismatch) ||
		errors.Is(err, os_sources.ErrKernelModuleMismatch) || errors.Is(err, os_sources.ErrMissingS4FS) ||
		errors.Is(err, os_sources.ErrMissingDriver) || errors.Is(err, os_sources.ErrMissingFirmware) ||
		errors.Is(err, os_sources.ErrBootProtocolMismatch) || errors.Is(err, os_sources.ErrMissingRequiredOutput) ||
		errors.Is(err, os_sources.ErrDuplicateOwner) || errors.Is(err, os_sources.ErrPathCollision) ||
		errors.Is(err, os_sources.ErrRootOnlyBoardReplace) || errors.Is(err, os_sources.ErrReconciliationFailed):
		snap.Phase = HandoffPhase_HANDOFF_PHASE_INCOMPATIBLE
		snap.Outcome = &HandoffSnapshot_Incompatible{Incompatible: &HandoffOutcomeIncompatible{Reason: msg, Issues: []string{msg}}}
	default:
		snap.Phase = HandoffPhase_HANDOFF_PHASE_FAILED
		snap.Outcome = &HandoffSnapshot_Failed{Failed: &HandoffOutcomeFailed{Reason: msg}}
	}
	return snap
}

// _ is a type assertion.
var _ SRPCOSSourcesServiceServer = (*Service)(nil)
