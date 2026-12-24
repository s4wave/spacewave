package os_build_service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	os_build "github.com/s4wave/spacewave/os/build"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

const (
	// handoffRoleArtifactPrefix prefixes verified system-source role artifacts
	// exposed for InspectArtifactTree and PromoteArtifact (for example, "role:base_root").
	handoffRoleArtifactPrefix = "role:"
	// handoffStepName labels the post-board system sources assembly step on RunSnapshot.
	handoffStepName = "sources-handoff"
)

// needsSystemSourcesAssembly reports whether ws selects SPACEWAVE_OS with a
// configured SystemSourcesConfig requiring AssembleForBuildRun after the board
// adapter Forge Job finishes.
func needsSystemSourcesAssembly(ws *os_workspace.SkiffOSWorkspace) bool {
	if ws == nil || ws.GetSourceMode() != os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS {
		return false
	}
	sys := ws.GetSystemSources()
	if sys.SizeVT() == 0 {
		return false
	}
	return sys.GetBaseRoot().GetProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN ||
		sys.GetKernel().GetProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_UNKNOWN
}

// combineInputDigest folds providerPinsDigest deterministically into baseDigest
// when non-empty, leaving non-SPACEWAVE_OS digests unchanged.
func combineInputDigest(baseDigest, providerPinsDigest string) string {
	// Return baseDigest unchanged when no provider pins are present, else hash both.
	cleanProv := strings.TrimSpace(providerPinsDigest)
	if cleanProv == "" {
		return baseDigest
	}
	h := sha256.New()
	_, _ = h.Write([]byte("build=" + baseDigest + "\x00providers=" + cleanProv + "\x00"))
	return hex.EncodeToString(h.Sum(nil))
}

// combinePlanDigest folds providerPinsDigest deterministically into planDigest
// when non-empty so PlanBuild and StartBuild bind exact provider selections.
func combinePlanDigest(planDigest, providerPinsDigest string) string {
	// Return planDigest unchanged when no provider pins are present, else hash both.
	cleanProv := strings.TrimSpace(providerPinsDigest)
	if cleanProv == "" {
		return planDigest
	}
	h := sha256.New()
	_, _ = h.Write([]byte("plan=" + planDigest + "\x00providers=" + cleanProv + "\x00"))
	return hex.EncodeToString(h.Sum(nil))
}

// assembleSystemSourcesForRun invokes os/sources/service.AssembleForBuildRun
// inside run's existing disposable child Space, Cluster, and official Forge
// Worker placement after the board adapter Forge Job succeeds.
func (s *Service) assembleSystemSourcesForRun(
	ctx context.Context,
	run *managedRun,
	rawSnap *os_build.RunSnapshot,
) (*os_sources.HandoffManifest, error) {
	// Derive the target profile and verify server-owned sandbox toolroot prerequisites.
	var rs *IsolatedRunSpace
	if run != nil {
		rs = run.getRunSpace()
	}
	if run == nil || run.workspace == nil || rs == nil || rs.Child == nil {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, "run workspace and child space are required for sources assembly")
	}
	profile, err := os_sources_service.DeriveTargetProfile(run.workspace)
	if err != nil {
		return nil, err
	}

	// Resolve server-owned sandbox toolroot and guard before staging providers.
	stageMode := s.sourcesStageMode
	if stageMode == "" {
		stageMode = os_sources.StageModeSandbox
	}
	toolRoot, guard, err := s.resolveSourcesToolRoot(stageMode)
	if err != nil {
		return nil, err
	}

	// Build verified board adapter role outputs from the completed board Forge Job.
	boardOutputs, err := s.buildBoardRoleOutputs(ctx, run, rawSnap, profile)
	if err != nil {
		return nil, err
	}

	// Bind AssembleForBuildRun to the exact same disposable child Space, Cluster,
	// and live approved Forge Worker placement so admission stays unified.
	peerID := strings.TrimSpace(rs.WorkerPeerID)
	if peerID == "" {
		peerID = run.device.DevicePeerID
	}
	sender := s.authorizer.WriterPeerID()
	if sender == "" && peerID != "" {
		if decoded, decErr := peer.IDB58Decode(peerID); decErr == nil {
			sender = decoded
		}
	}
	placement := &forge_worker.Placement{
		WorkerObjectKey: run.device.WorkerKey,
		PeerId:          peerID,
	}

	// Execute real provider staging and unified handoff assembly inside child Space.
	return os_sources_service.AssembleForBuildRun(ctx, os_sources_service.AssembleForBuildRunRequest{
		ParentSpaceID:    s.parentSpaceID,
		ParentWS:         s.parentWS,
		Workspace:        run.workspace.CloneVT(),
		ChildEngine:      rs.Child.Engine,
		ChildWS:          rs.Child.WorldState,
		ChildClusterKey:  rs.ClusterKey,
		Sender:           sender,
		Placement:        placement,
		ToolRoot:         toolRoot,
		ToolRootGuard:    guard,
		SandboxRunner:    s.sourcesSandboxRunner,
		StageMode:        stageMode,
		BoardRoleOutputs: boardOutputs,
		Registry:         s.sourcesRegistry,
		Verifier:         s.sourcesVerifier,
		Now:              s.nowFn().UTC(),
	})
}

// ValidateSourcesToolRoot enforces dedicated trusted toolroot confinement for a
// server-owned sources SandboxRoot. Any host toolroot lacking an explicit
// TrustedToolRootGuard or failing ValidateToolRoot is rejected fail-closed (F10).
func ValidateSourcesToolRoot(
	root *forge_sandbox.SandboxRoot,
	guard *os_sources.TrustedToolRootGuard,
) (*forge_sandbox.SandboxRoot, *os_sources.TrustedToolRootGuard, error) {
	// Return nil when no sources toolroot was configured.
	if root == nil {
		return nil, nil, nil
	}
	if hr := root.GetHost(); hr != nil {
		if guard == nil {
			return nil, nil, errors.Wrap(os_sources_service.ErrToolRootRequired, "explicit TrustedToolRootGuard is required for host sources toolroot")
		}
		resolved, err := guard.ValidateToolRoot(hr.GetHostPath())
		if err != nil {
			return nil, nil, errors.Wrap(os_sources_service.ErrToolRootRequired, err.Error())
		}
		return &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: resolved},
			},
		}, guard, nil
	}
	return root, guard, nil
}

// resolveSourcesToolRoot returns the validated server-owned SandboxRoot and
// TrustedToolRootGuard used by AssembleForBuildRun, failing closed when a host
// toolroot lacks an explicit guard or fails validation (F10).
func (s *Service) resolveSourcesToolRoot(
	stageMode os_sources.StageMode,
) (*forge_sandbox.SandboxRoot, *os_sources.TrustedToolRootGuard, error) {
	// Validate explicit sources toolroot strictly through ValidateSourcesToolRoot.
	if s.sourcesToolRoot != nil {
		return ValidateSourcesToolRoot(s.sourcesToolRoot, s.sourcesToolRootGuard)
	}

	// Fall back to server-owned build ToolRoot only when an explicit guard validates it.
	if s.toolRoot != nil && strings.TrimSpace(s.toolRoot.HostPath) != "" {
		candidate := &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: filepath.Clean(s.toolRoot.HostPath)},
			},
		}
		return ValidateSourcesToolRoot(candidate, s.sourcesToolRootGuard)
	}
	if stageMode == os_sources.StageModeSandbox {
		return nil, nil, errors.Wrap(os_sources_service.ErrToolRootRequired, "server-owned guarded tool root is required for sources assembly")
	}
	return nil, nil, nil
}

// buildBoardRoleOutputs inspects the actual verified board Forge Job output
// trees in childWS and constructs honest os_sources.StagedOutput descriptors for
// every board-owned role, failing closed whenever required artifacts or metadata
// are absent rather than echoing TargetProfile fields (F2).
func (s *Service) buildBoardRoleOutputs(
	ctx context.Context,
	run *managedRun,
	rawSnap *os_build.RunSnapshot,
	profile *os_sources.TargetProfile,
) ([]*os_sources.StagedOutput, error) {
	// Allow tests or board adapters to supply custom role outputs directly.
	if s.sourcesBoardRoleOutputsFn != nil {
		return s.sourcesBoardRoleOutputsFn(ctx, rawSnap, profile)
	}
	rs := run.getRunSpace()
	if rs == nil || rs.Child == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "child space disposed before inspecting board output")
	}

	// Locate the verified primary output tree as fallback when a role lacks a dedicated output tree.
	primaryTree := strings.TrimSpace(run.plan.PrimaryOutputTree)
	if primaryTree == "" {
		primaryTree = "images"
	}
	primaryRef, err := findTaskOutputRef(rawSnap, run.plan, run.plan.PrimaryOutputStep, primaryTree)
	if err != nil {
		return nil, errors.Wrap(err, "locate verified board adapter primary output")
	}

	// Collect board-adapter-owned roles in deterministic order.
	boardProv := profile.OutputOwners[os_sources.OutputRoleBootloader]
	if boardProv == "" {
		boardProv = os_sources.ProviderSkiffOS
	}
	roles := make([]os_sources.OutputRole, 0, len(profile.RequiredOutputs))
	for _, role := range profile.RequiredOutputs {
		if profile.OutputOwners[role] == boardProv {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)

	// Inspect each distinct board output BlockRef once and build honest per-role StagedOutputs.
	inspectedByRef := make(map[string]*inspectedBoardTree)
	now := s.nowFn().UTC()
	out := make([]*os_sources.StagedOutput, 0, len(roles))
	for _, role := range roles {
		roleTreeName, roleRef := locateBoardRoleOutputRef(rawSnap, run.plan, role, primaryTree, primaryRef)
		refKey := roleRef.MarshalString()
		insp, ok := inspectedByRef[refKey]
		if !ok {
			insp, err = inspectBoardOutputTree(ctx, rs.Child.WorldState, run.plan, rawSnap, boardProv, roleTreeName, roleRef)
			if err != nil {
				return nil, errors.Wrapf(err, "inspect board output tree %q for role %s", roleTreeName, role)
			}
			inspectedByRef[refKey] = insp
		}

		// Anchor the verified board role tree in childEngine so UnixFSObjectKey resolves with encryption transforms.
		objKey := "os/build/handoff/" + run.runID + "/board/" + string(role)
		if err := anchorBoardRoleObject(ctx, rs.Child.Engine, objKey, roleRef); err != nil {
			return nil, errors.Wrapf(err, "anchor verified board output for role %s", role)
		}

		// Populate StagedOutput strictly from inspected board artifacts and reject absent outputs.
		st, err := buildVerifiedBoardStagedOutput(boardProv, role, run.plan.PlanDigest, objKey, roleRef, insp, profile, now)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// locateBoardRoleOutputRef checks whether the completed board Forge Job emitted
// a dedicated output tree for role before falling back to primaryTree/primaryRef.
func locateBoardRoleOutputRef(
	rawSnap *os_build.RunSnapshot,
	plan *os_build.Plan,
	role os_sources.OutputRole,
	primaryTree string,
	primaryRef *block.BlockRef,
) (string, *block.BlockRef) {
	// Prefer an explicit task output named after role when present.
	if ref, err := findTaskOutputRef(rawSnap, plan, plan.PrimaryOutputStep, string(role)); err == nil && ref != nil && !ref.GetEmpty() {
		return string(role), ref
	}
	return primaryTree, primaryRef
}

// anchorBoardRoleObject records roleRef as a real UnixFS World object in the
// disposable child Space without copying blocks so resolveVerifiedHandoffRootRef
// always preserves encryption transforms.
func anchorBoardRoleObject(
	ctx context.Context,
	childEngine world.Engine,
	objKey string,
	roleRef *block.BlockRef,
) error {
	// Create or atomically update the child Space object pointing to roleRef.
	if childEngine == nil || roleRef == nil || roleRef.GetEmpty() {
		return errors.Wrap(os_build.ErrOutputUnreadable, "child engine and role root ref are required")
	}
	target := &bucket.ObjectRef{RootRef: roleRef.CloneVT()}
	return world.ExecTransaction(ctx, childEngine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create the UnixFS World object or update its root ref if already present.
		obj, exists, err := ws.GetObject(ctx, objKey)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if !exists {
			created, cerr := ws.CreateObject(ctx, objKey, target)
			world.ReleaseObjectState(created)
			if cerr != nil {
				return cerr
			}
			return world_types.SetObjectType(ctx, ws, objKey, unixfs_world.FSNodeTypeID)
		}
		curRef, _, rerr := obj.GetRootRef(ctx)
		if rerr != nil {
			return rerr
		}
		_, serr := obj.SetRootRef(ctx, target, curRef)
		return serr
	})
}

// buildVerifiedBoardStagedOutput constructs a StagedOutput strictly from
// inspected board artifacts and fails closed when required role artifacts or
// compatibility metadata are missing (F2).
func buildVerifiedBoardStagedOutput(
	boardProv os_sources.ProviderKind,
	role os_sources.OutputRole,
	planDigest string,
	objKey string,
	roleRef *block.BlockRef,
	insp *inspectedBoardTree,
	profile *os_sources.TargetProfile,
	now time.Time,
) (*os_sources.StagedOutput, error) {
	// Initialize StagedOutput with verified UnixFS and trust evidence (no echoed profile fields).
	st := &os_sources.StagedOutput{
		Provider:              boardProv,
		Role:                  role,
		CanSupplyBoardAdapter: true,
		PlanDigest:            planDigest,
		UnixFSObjectKey:       objKey,
		UnixFSRootRef:         roleRef.MarshalString(),
		ManifestDigest:        insp.Manifest.Digest,
		TotalBytes:            insp.Manifest.TotalBytes,
		FileCount:             len(insp.Manifest.Entries),
		DetectedArch:          insp.DetectedArch,
		SandboxIsolated:       true,
		Trust: os_sources.TrustEvidence{
			Provider:          boardProv,
			Scheme:            "digest-pin",
			KeyIDs:            []string{planDigest},
			VerifiedAt:        now,
			Verified:          true,
			ReleaseAuthorized: false,
		},
	}

	// Enforce honest role-specific presence and extract strictly verified evidence.
	switch role {
	case os_sources.OutputRoleBootloader:
		if !insp.HasBootloaderArtifact {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board output tree %q lacks bootloader artifacts", insp.Manifest.Name)
		}
		proto := selectDetectedBootProtocol(insp, profile.BootProtocol)
		if proto == "" {
			return nil, errors.Wrapf(os_sources.ErrBootProtocolMismatch, "board bootloader output %q has no detectable boot protocol", insp.Manifest.Name)
		}
		if profile.Arch != "" && insp.DetectedArch == "" {
			return nil, errors.Wrapf(os_sources.ErrArchMismatch, "board bootloader output %q lacks verifiable architecture evidence", insp.Manifest.Name)
		}
		st.BootProtocol = proto

	case os_sources.OutputRoleKernel:
		if !insp.HasKernelImage {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board output tree %q lacks a kernel image", insp.Manifest.Name)
		}
		if profile.Arch != "" && insp.DetectedArch == "" {
			return nil, errors.Wrapf(os_sources.ErrArchMismatch, "board kernel output %q lacks verifiable architecture evidence", insp.Manifest.Name)
		}
		krel := insp.KernelRelease
		if krel == "" {
			krel = insp.ModuleRelease
		}
		if krel == "" {
			return nil, errors.Wrapf(os_sources.ErrKernelModuleMismatch, "board kernel output %q lacks verifiable kernel release metadata", insp.Manifest.Name)
		}
		st.KernelRelease = krel
		st.KernelConfigMode = os_sources.KernelConfigModeSourceKconfig
		st.KernelConfig = maps.Clone(insp.KernelConfig)
		st.DetectedDrivers = sortedStringKeys(insp.DetectedDrivers)

	case os_sources.OutputRoleModules:
		if !insp.HasModulesTree {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board output tree %q lacks a kernel modules tree", insp.Manifest.Name)
		}
		if profile.Arch != "" && insp.DetectedArch == "" {
			return nil, errors.Wrapf(os_sources.ErrArchMismatch, "board modules output %q lacks verifiable architecture evidence", insp.Manifest.Name)
		}
		if insp.ModuleRelease == "" {
			return nil, errors.Wrapf(os_sources.ErrKernelModuleMismatch, "board modules output %q lacks verifiable module release version", insp.Manifest.Name)
		}
		st.KernelRelease = insp.ModuleRelease
		st.KernelConfigMode = os_sources.KernelConfigModeSourceKconfig
		st.KernelConfig = maps.Clone(insp.KernelConfig)
		st.DetectedDrivers = sortedStringKeys(insp.DetectedDrivers)

	case os_sources.OutputRoleFirmware:
		if !insp.HasFirmwareFiles {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board output tree %q lacks firmware files", insp.Manifest.Name)
		}
		st.DetectedFirmware = sortedStringKeys(insp.DetectedFirmware)

	case os_sources.OutputRoleDeviceTrees:
		if !insp.HasDeviceTree {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board output tree %q lacks device tree (.dtb/.dtbo) files", insp.Manifest.Name)
		}

	case os_sources.OutputRoleInitramfsInputs:
		if !insp.HasInitramfsInputs {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board output tree %q lacks initramfs input artifacts", insp.Manifest.Name)
		}

	case os_sources.OutputRoleBaseRoot:
		if !insp.HasUserspaceELF || insp.DetectedArch == "" {
			return nil, errors.Wrapf(os_sources.ErrMissingRequiredOutput, "board base_root output %q lacks verifiable userspace ELF binaries", insp.Manifest.Name)
		}
		st.DetectedABI = insp.DetectedABI
		st.FileOwners = slices.Clone(insp.FileOwners)
		st.Services = slices.Clone(insp.Services)
		st.PackageDB = insp.PackageDB
		st.DetectedFirmware = sortedStringKeys(insp.DetectedFirmware)
		reconcile, rerr := os_sources.ReconcileRootEntries(profile.RootPolicy, st.FileOwners, st.Services, st.PackageDB)
		if rerr != nil {
			return nil, rerr
		}
		st.Reconciliation = reconcile
	}
	return st, nil
}

// attachHandoffOutputsToSnapshot registers each verified HandoffManifest role
// UnixFS root ref onto rawSnap so InspectArtifactTree and PromoteArtifact
// (via ChildSpace.PromoteVerifiedOutputs) can inspect and promote them cleanly.
func attachHandoffOutputsToSnapshot(
	ctx context.Context,
	childWS world.WorldState,
	rawSnap *os_build.RunSnapshot,
	manifest *os_sources.HandoffManifest,
) error {
	// Skip when either snapshot or manifest is absent.
	if rawSnap == nil || manifest == nil {
		return nil
	}
	if rawSnap.Artifacts == nil {
		rawSnap.Artifacts = make(map[string]*os_build.TreeManifest)
	}
	if rawSnap.Tasks == nil {
		rawSnap.Tasks = make(map[string]*os_build.TaskSnapshot)
	}
	outputRefs := make(map[string]*block.BlockRef, len(manifest.Outputs))

	// Resolve each role's transform-complete UnixFS root BlockRef in deterministic role order.
	roles := make([]os_sources.OutputRole, 0, len(manifest.Outputs))
	for role := range manifest.Outputs {
		roles = append(roles, role)
	}
	slices.Sort(roles)
	for _, role := range roles {
		st := manifest.Outputs[role]
		if st == nil || strings.TrimSpace(st.UnixFSRootRef) == "" {
			continue
		}
		ref, err := resolveVerifiedHandoffRootRef(ctx, childWS, st)
		if err != nil {
			return errors.Wrapf(err, "resolve verified handoff UnixFS root ref for role %s", role)
		}
		artName := handoffRoleArtifactPrefix + string(role)
		verifiedTree, verr := inspectHandoffRoleTree(ctx, childWS, artName, ref)
		if verr != nil {
			return errors.Wrapf(verr, "verify handoff UnixFS tree for role %s", role)
		}
		outputRefs[artName] = ref
		rawSnap.Artifacts[artName] = &os_build.TreeManifest{
			Name:       artName,
			RootRef:    st.UnixFSRootRef,
			EntryCount: verifiedTree.EntryCount,
			TotalBytes: verifiedTree.TotalBytes,
			Digest:     verifiedTree.Digest,
		}
	}
	if len(outputRefs) == 0 {
		return nil
	}

	// Attach a completed handoff task so ChildSpace.PromoteVerifiedOutputs locates each ref.
	rawSnap.Tasks[handoffStepName] = &os_build.TaskSnapshot{
		Name:       handoffStepName,
		State:      "complete",
		Complete:   true,
		OutputRefs: outputRefs,
	}
	return nil
}

// resolveVerifiedHandoffRootRef resolves the live transform-complete BlockRef
// for st from childWS via st.UnixFSObjectKey and verifies its identity matches
// st.UnixFSRootRef. Whenever UnixFSObjectKey is non-empty, lookup errors or
// missing objects fail closed without silent B58 fallback (F10).
func resolveVerifiedHandoffRootRef(
	ctx context.Context,
	childWS world.WorldState,
	st *os_sources.StagedOutput,
) (*block.BlockRef, error) {
	// Resolve anchored child Space World objects fail-closed to preserve encryption transforms.
	objKey := strings.TrimSpace(st.UnixFSObjectKey)
	if objKey != "" {
		if childWS == nil {
			return nil, errors.Wrapf(os_build.ErrOutputUnreadable, "child world state required to resolve handoff object %q", objKey)
		}
		obj, exists, err := childWS.GetObject(ctx, objKey)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return nil, errors.Wrapf(err, "lookup child handoff object %q", objKey)
		}
		if !exists || obj == nil {
			return nil, errors.Wrapf(os_build.ErrOutputUnreadable, "child handoff object %q not found", objKey)
		}
		objRef, _, refErr := obj.GetRootRef(ctx)
		if refErr != nil {
			return nil, errors.Wrapf(refErr, "read child handoff object %q root ref", objKey)
		}
		ref := objRef.GetRootRef()
		if ref == nil || ref.GetEmpty() {
			return nil, errors.Wrapf(os_build.ErrOutputUnreadable, "child handoff object %q has empty root ref", objKey)
		}
		if ref.MarshalString() != st.UnixFSRootRef {
			return nil, errors.Errorf("child object %q root %s does not match handoff ref %s", objKey, ref.MarshalString(), st.UnixFSRootRef)
		}
		return ref.CloneVT(), nil
	}

	// Decode the marshaled BlockRef string only when st carries no anchored World object key.
	return block.UnmarshalBlockRefB58(st.UnixFSRootRef)
}

// inspectHandoffRoleTree walks a verified handoff role UnixFS tree at rootRef
// inside childWS, reading symlinks via child.Readlink(ctx, "") so real rootfs
// symlinks (for example bin/sh -> /usr/bin/dash) inspect cleanly.
func inspectHandoffRoleTree(
	ctx context.Context,
	childWS world.WorldState,
	name string,
	rootRef *block.BlockRef,
) (*os_build.TreeManifest, error) {
	// Walk every directory, file, and symlink entry beneath rootRef.
	var entries []os_build.ArtifactEntry
	var totalBytes int64
	err := childWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Start over on a replay.
		entries, totalBytes = nil, 0

		// Open a read-only UnixFS directory cursor at rootRef.
		treeCs := cs.Clone()
		treeCs.SetRootRef(rootRef)
		treeFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, herr := unixfs.NewFSHandle(treeFS)
		if herr != nil {
			return herr
		}
		defer handle.Release()
		return walkHandoffUnixFSTree(ctx, handle, "", &entries, &totalBytes)
	})
	if err != nil {
		return nil, errors.Wrapf(os_build.ErrOutputUnreadable, "read handoff role tree %q: %v", name, err)
	}

	// Sort entries deterministically and compute the canonical manifest digest.
	slices.SortFunc(entries, func(a, b os_build.ArtifactEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	h := sha256.New()
	for _, e := range entries {
		_, _ = h.Write([]byte(
			e.Path + "\x00" +
				strconv.FormatInt(e.Size, 10) + "\x00" +
				strconv.FormatUint(uint64(e.Mode), 8) + "\x00" +
				e.SHA256 + "\x00" +
				e.SymlinkTarget + "\x00",
		))
	}
	return &os_build.TreeManifest{
		Name:       name,
		RootRef:    rootRef.MarshalString(),
		EntryCount: len(entries),
		TotalBytes: totalBytes,
		Digest:     hex.EncodeToString(h.Sum(nil)),
		Entries:    entries,
	}, nil
}

// walkHandoffUnixFSTree recursively reads directories, symlinks, and files under dir.
func walkHandoffUnixFSTree(
	ctx context.Context,
	dir *unixfs.FSHandle,
	prefix string,
	out *[]os_build.ArtifactEntry,
	totalBytes *int64,
) error {
	// Read directory entries before recursing into children.
	var dirents []unixfs.FSCursorDirent
	if err := dir.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		dirents = append(dirents, ent)
		return nil
	}); err != nil {
		return err
	}
	for _, ent := range dirents {
		name := ent.GetName()
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		if ent.GetIsDirectory() {
			child, err := dir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			err = walkHandoffUnixFSTree(ctx, child, rel, out, totalBytes)
			child.Release()
			if err != nil {
				return err
			}
			continue
		}
		if ent.GetIsSymlink() {
			child, err := dir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			parts, isAbs, targetErr := child.Readlink(ctx, "")
			child.Release()
			if targetErr != nil {
				return targetErr
			}
			target := strings.Join(parts, "/")
			if isAbs {
				target = "/" + target
			}
			*out = append(*out, os_build.ArtifactEntry{
				Path:          rel,
				Mode:          fs.ModeSymlink | 0o777,
				SymlinkTarget: target,
			})
			continue
		}
		if ent.GetIsFile() {
			f, err := unixfs_iofs.NewFS(ctx, dir).Open(name)
			if err != nil {
				return err
			}
			stat, statErr := f.Stat()
			if statErr != nil {
				_ = f.Close()
				return statErr
			}
			h := sha256.New()
			n, copyErr := io.Copy(h, f)
			_ = f.Close()
			if copyErr != nil {
				return copyErr
			}
			*totalBytes += n
			*out = append(*out, os_build.ArtifactEntry{
				Path:   rel,
				Size:   n,
				Mode:   stat.Mode(),
				SHA256: hex.EncodeToString(h.Sum(nil)),
			})
		}
	}
	return nil
}

// attachPersistedHandoffOutputs restores verified handoff role outputs from a
// persisted BuildRunRecord onto rawSnap by re-verifying every persisted UnixFS
// role tree inside childWS as authority, ensuring post-disposal and post-restart
// snapshots, InspectArtifactTree, and PromoteArtifact carry real per-role
// digests, file counts, and byte sizes without invented values.
func attachPersistedHandoffOutputs(
	ctx context.Context,
	childWS world.WorldState,
	rawSnap *os_build.RunSnapshot,
	rec *BuildRunRecord,
) error {
	// Skip when no persisted handoff outputs exist on rec.
	if rawSnap == nil || rec == nil || len(rec.GetHandoffOutputs()) == 0 {
		return nil
	}
	if childWS == nil {
		return errors.Wrap(os_build.ErrOutputUnreadable, "child world state is required to verify persisted handoff outputs")
	}
	if rawSnap.Artifacts == nil {
		rawSnap.Artifacts = make(map[string]*os_build.TreeManifest)
	}
	if rawSnap.Tasks == nil {
		rawSnap.Tasks = make(map[string]*os_build.TaskSnapshot)
	}

	// Decode and verify each persisted role UnixFS tree against childWS blocks.
	outputRefs := make(map[string]*block.BlockRef, len(rec.GetHandoffOutputs()))
	for _, out := range rec.GetHandoffOutputs() {
		name := strings.TrimSpace(out.GetName())
		rawRef := strings.TrimSpace(out.GetRootRef())
		if name == "" || rawRef == "" {
			continue
		}
		ref, err := block.UnmarshalBlockRefB58(rawRef)
		if err != nil {
			return errors.Wrapf(err, "decode persisted handoff output %q", name)
		}
		verifiedTree, verr := inspectHandoffRoleTree(ctx, childWS, name, ref)
		if verr != nil {
			return errors.Wrapf(verr, "verify persisted handoff output %q", name)
		}
		if savedDigest := strings.TrimSpace(out.GetDigest()); savedDigest != "" {
			if verifiedTree.Digest != savedDigest ||
				clampUint32(verifiedTree.EntryCount) != out.GetEntryCount() ||
				verifiedTree.TotalBytes != out.GetTotalBytes() {
				return errors.Wrapf(
					os_build.ErrOutputUnreadable,
					"persisted handoff output %q failed UnixFS verification (digest=%s want=%s entries=%d want=%d bytes=%d want=%d)",
					name,
					verifiedTree.Digest,
					savedDigest,
					verifiedTree.EntryCount,
					out.GetEntryCount(),
					verifiedTree.TotalBytes,
					out.GetTotalBytes(),
				)
			}
		}
		outputRefs[name] = ref
		rawSnap.Artifacts[name] = &os_build.TreeManifest{
			Name:       name,
			RootRef:    ref.MarshalString(),
			EntryCount: verifiedTree.EntryCount,
			TotalBytes: verifiedTree.TotalBytes,
			Digest:     verifiedTree.Digest,
		}
	}
	if len(outputRefs) == 0 {
		return nil
	}
	rawSnap.Tasks[handoffStepName] = &os_build.TaskSnapshot{
		Name:       handoffStepName,
		State:      "complete",
		Complete:   true,
		OutputRefs: outputRefs,
	}
	return nil
}
