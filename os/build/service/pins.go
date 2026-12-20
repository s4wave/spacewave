package os_build_service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_git "github.com/s4wave/spacewave/db/git/unixfs"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

const (
	// defaultResolverVersion identifies the os/build/service plan resolver when
	// callers omit an explicit resolver version override.
	defaultResolverVersion = "os-build-service/v1"
	// sourceKindUnixFS identifies a pinned Space World UnixFS tree source.
	sourceKindUnixFS = "unixfs"
	// sourceKindGitRepo identifies a pinned Space World Git repository commit.
	sourceKindGitRepo = "git-repo"
	// sourceKindGitWorktree identifies a pinned Space World Git worktree object.
	sourceKindGitWorktree = "git-worktree"
	// sourceKindOverrides identifies synthesized workspace override fragments.
	sourceKindOverrides = "overrides"
	// defaultWholeBuildMemoryCap caps derived whole-board step memory reservation (16 GiB).
	defaultWholeBuildMemoryCap = 16 << 30
	// defaultGraphPackageMilliCPU targets 2 vCPU per concurrent graph package task.
	defaultGraphPackageMilliCPU = 2000
	// defaultGraphPackageMemoryBytes targets 6 GiB per concurrent graph package task.
	defaultGraphPackageMemoryBytes = 6 << 30
	// minBuildMilliCPU is the minimum CPU reservation floor.
	minBuildMilliCPU = 1000
	// defaultMaxBuildJobs caps derived Buildroot make -j parallelism for one step.
	defaultMaxBuildJobs = 16
)

// ResolvedWorkspace captures the validated saved SkiffOSWorkspace, its verified
// pinned Space World sources, and the resulting os_build.BuildSpec.
type ResolvedWorkspace struct {
	// WorkspaceKey is the validated parent Space os/workspace object key.
	WorkspaceKey string
	// Workspace is the saved SkiffOSWorkspace proto loaded from the parent World.
	Workspace *os_workspace.SkiffOSWorkspace
	// Spec is the validated os_build.BuildSpec derived strictly from saved pins.
	Spec *os_build.BuildSpec
	// Pins is the corresponding os_build_showinfo.BuildPins for graph previews.
	Pins *os_build_showinfo.BuildPins
	// Sources lists every verified source input to materialize into the child Space.
	Sources []ResolvedInput
	// ReadInputKeys lists the exact parent Space object keys authorized for read-only copy.
	ReadInputKeys map[string]struct{}
	// DownloadsCacheKey holds the reserved per-Space shared downloads cache key
	// when EffectiveDownloadsMode(Workspace) is DOWNLOADS_MODE_SHARED_CACHE.
	DownloadsCacheKey string
	// ProviderPinsDigest is the deterministic SHA-256 hex digest over verified
	// SPACEWAVE_OS SystemSourcesConfig provider pins (empty for non-provider builds).
	ProviderPinsDigest string
	// InputDigest is the deterministic SHA-256 hex digest over Spec and all verified pins.
	InputDigest string
}

// ResolvePinnedWorkspace loads workspaceKey from parentWS, verifies every
// saved revision and source pin against parentWS without touching host paths,
// and constructs a validated os_build.BuildSpec and os_build_showinfo.BuildPins.
func ResolvePinnedWorkspace(
	ctx context.Context,
	parentWS world.WorldState,
	parentSpaceID string,
	req *PlanBuildRequest,
	toolRoot *os_build.ToolRoot,
	defaultBuildEnvDigest string,
	defaultResolverVer string,
	entrypoints buildEntrypoints,
) (*ResolvedWorkspace, error) {
	// Validate workspace key, build mode, and environment/resolver pins.
	if parentWS == nil || req == nil {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, "parent world state and plan request are required")
	}
	wsKey, err := ValidateWorldObjectKey(req.GetWorkspaceKey())
	if err != nil {
		return nil, err
	}
	mode, err := buildModeFromProto(req.GetMode())
	if err != nil {
		return nil, err
	}

	// Enforce server-owned build environment digest (refuse caller overrides that conflict).
	serverEnvDigest := strings.TrimSpace(defaultBuildEnvDigest)
	if serverEnvDigest == "" && toolRoot != nil {
		serverEnvDigest = strings.TrimSpace(toolRoot.Digest)
	}
	callerEnvDigest := strings.TrimSpace(req.GetBuildEnvDigest())
	if callerEnvDigest != "" && serverEnvDigest != "" && callerEnvDigest != serverEnvDigest {
		return nil, errors.Wrapf(
			ErrSourcePinMismatch,
			"caller build_env_digest %q conflicts with server-owned build environment digest %q",
			callerEnvDigest,
			serverEnvDigest,
		)
	}
	buildEnvDigest := serverEnvDigest
	if buildEnvDigest == "" {
		buildEnvDigest = callerEnvDigest
	}
	if buildEnvDigest == "" {
		return nil, errors.Wrap(ErrUnpinnedSource, "build_env_digest pin is required")
	}

	// Apply default resolver version pin when omitted.
	resolverVer := strings.TrimSpace(defaultResolverVer)
	if resolverVer == "" {
		resolverVer = defaultResolverVersion
	}

	// Read and validate the saved SkiffOSWorkspace from parentWS.
	ws, err := loadSavedWorkspace(ctx, parentWS, wsKey)
	if err != nil {
		return nil, err
	}
	if err := validateSavedWorkspace(ws, req.GetExpectedWorkspaceRevision()); err != nil {
		return nil, err
	}

	// Resolve and verify every pinned Space World source and unified cfg tree referenced by ws.
	sources, readKeys, extraEnv, err := resolveWorkspaceSources(ctx, parentWS, wsKey, ws)
	if err != nil {
		return nil, err
	}

	// Verify SPACEWAVE_OS provider pins via os/sources/service, authorize their
	// parent Space read keys, and fold ProviderPinsDigest into InputDigest.
	var providerPinsDigest string
	if ws.GetSourceMode() == os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS && ws.GetSystemSources().SizeVT() != 0 {
		provPins, perr := os_sources_service.ValidateWorkspaceProviderPins(ctx, parentWS, ws)
		if perr != nil {
			return nil, perr
		}
		for k := range provPins.ReadInputKeys {
			readKeys[k] = struct{}{}
		}
		providerPinsDigest = provPins.PinsDigest
		if extraEnv == nil {
			extraEnv = make(map[string]string)
		}
		extraEnv["SW_SYSTEM_SOURCES_PINS_DIGEST"] = providerPinsDigest
	}

	// Construct and validate the frozen os_build.BuildSpec and show-info BuildPins.
	spec, err := buildSpecFromWorkspace(wsKey, ws, mode, parentSpaceID, toolRoot, buildEnvDigest, resolverVer, sources, extraEnv, req, entrypoints)
	if err != nil {
		return nil, err
	}
	pins := &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   spec.CombinedConfigDigest(),
		BuildrootRevision:    spec.BuildrootRevision,
		SkiffOSRevision:      spec.SkiffOSRevision,
		ContainerImageDigest: spec.ContainerImageDigest,
		BuildEnvDigest:       spec.BuildEnvDigest,
		ResolverVersion:      spec.ResolverVersion,
	}
	os_build.ApplyKernelConfigPin(pins, os_build.HashKernelConfigInputs(os_build.KernelConfigInputs{
		LinuxConfigDigest: spec.LinuxConfigDigest,
		LinuxRevision:     spec.LinuxRevision,
		Files:             collectComposedCfgKernelFiles(sources, extractComposedBuildrootConfig(sources)),
	}))
	return &ResolvedWorkspace{
		WorkspaceKey:       wsKey,
		Workspace:          ws,
		Spec:               spec,
		Pins:               pins,
		Sources:            sources,
		ReadInputKeys:      readKeys,
		DownloadsCacheKey:  findReservedDownloadsCacheKey(ws, readKeys),
		ProviderPinsDigest: providerPinsDigest,
		InputDigest:        combineInputDigest(spec.InputDigest(), providerPinsDigest),
	}, nil
}

// findReservedDownloadsCacheKey returns the per-Space downloads cache key
// reserved in readKeys for SHARED_CACHE workspaces, or "" for FIXED_SNAPSHOT.
func findReservedDownloadsCacheKey(ws *os_workspace.SkiffOSWorkspace, readKeys map[string]struct{}) string {
	// Skip shared cache resolution for explicit fixed-snapshot workspaces.
	if EffectiveDownloadsMode(ws) != os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE {
		return ""
	}
	if explicit := strings.TrimSpace(ws.GetDownloadsCacheKey()); explicit != "" {
		return explicit
	}
	for k := range readKeys {
		if strings.HasPrefix(k, downloadsCacheKeyPrefix) {
			return k
		}
	}
	return ""
}

// validateSavedWorkspace enforces that ws is valid, saved, pinned, and matches
// expectedRevision when non-zero.
func validateSavedWorkspace(ws *os_workspace.SkiffOSWorkspace, expectedRevision uint64) error {
	// Require a valid saved revision and match the caller's freshness fence.
	if err := ws.Validate(); err != nil {
		return errors.Wrap(os_build.ErrInvalidSpec, err.Error())
	}
	if ws.GetDraftRevision() == 0 {
		return errors.Wrap(ErrUnpinnedSource, "workspace must be saved (draft_revision > 0) before planning")
	}
	if expectedRevision > 0 && ws.GetDraftRevision() != expectedRevision {
		return errors.Wrapf(
			ErrPlanStale,
			"saved workspace revision is %d, expected %d",
			ws.GetDraftRevision(),
			expectedRevision,
		)
	}

	// Require immutable Buildroot or SkiffOS revision and resolved config digest pins.
	hasBuildrootRev := strings.TrimSpace(ws.GetBuildrootRevision()) != ""
	hasSkiffOSPin := strings.TrimSpace(ws.GetSkiffosSourceKey()) != "" && strings.TrimSpace(ws.GetSkiffosRevision()) != ""
	if !hasBuildrootRev && !hasSkiffOSPin {
		return errors.Wrap(ErrUnpinnedSource, "workspace buildroot_revision (or pinned skiffos_source_key@skiffos_revision) is required")
	}
	if strings.TrimSpace(ws.GetBuildrootConfigDigest()) == "" {
		return errors.Wrap(ErrUnpinnedSource, "workspace buildroot_config_digest pin is required")
	}
	return nil
}

// buildSpecFromWorkspace constructs and validates an os_build.BuildSpec from
// a verified saved workspace and its resolved inputs.
func buildSpecFromWorkspace(
	wsKey string,
	ws *os_workspace.SkiffOSWorkspace,
	mode os_build.BuildMode,
	parentSpaceID string,
	toolRoot *os_build.ToolRoot,
	buildEnvDigest string,
	resolverVer string,
	sources []ResolvedInput,
	extraEnv map[string]string,
	req *PlanBuildRequest,
	entrypoints buildEntrypoints,
) (*os_build.BuildSpec, error) {
	// Extract ordered layer names and pinned input descriptors.
	layerNames := make([]string, 0, len(ws.GetLayers()))
	for _, layer := range ws.GetLayers() {
		if name := strings.TrimSpace(layer.GetName()); name != "" {
			layerNames = append(layerNames, name)
		}
	}
	pinnedInputs := make([]os_build.PinnedInput, 0, len(sources))
	for _, src := range sources {
		pinnedInputs = append(pinnedInputs, os_build.PinnedInput{
			Name:      src.Name,
			SourceKey: src.SourceKey,
			RootRef:   src.RootRef,
			Digest:    src.Pin,
		})
	}

	// Assemble and validate the Bubblewrap-isolated BuildSpec. Populate
	// board-aware primary kernel and rootfs defaults in both whole and graph
	// modes whenever callers omit required_outputs so graph builds never skip
	// binary image verification.
	reqOutputs := cleanRequiredOutputs(req.GetRequiredOutputs())
	if len(reqOutputs) == 0 {
		reqOutputs = defaultRequiredOutputs(ws)
	}
	reqImages := deriveImageRequirements(reqOutputs)
	brRev := strings.TrimSpace(ws.GetBuildrootRevision())
	if brRev == "" {
		brRev = strings.TrimSpace(ws.GetSkiffosRevision())
	}

	// Derive container pin alignment, reproducible gating, and step resource defaults.
	containerDigest := strings.TrimSpace(req.GetContainerImageDigest())
	if containerDigest == "" && toolRoot != nil {
		containerDigest = strings.TrimSpace(toolRoot.Digest)
	}
	reproducible := !req.GetDisableReproducible() && configEnablesReproducible(sources)
	stepCPU, stepMem, buildJobs := deriveStepResources(mode, nil)
	spec := &os_build.BuildSpec{
		WorkspaceKey:          wsKey,
		WorkspaceRevision:     ws.GetDraftRevision(),
		Board:                 strings.TrimSpace(ws.GetBoard()),
		Layers:                layerNames,
		Mode:                  mode,
		SpaceID:               strings.TrimSpace(parentSpaceID),
		ToolRoot:              toolRoot,
		SkiffOSRevision:       strings.TrimSpace(ws.GetSkiffosRevision()),
		BuildrootRevision:     brRev,
		LinuxRevision:         strings.TrimSpace(ws.GetLinuxRevision()),
		BuildrootConfigDigest: strings.TrimSpace(ws.GetBuildrootConfigDigest()),
		LinuxConfigDigest:     deriveSpecLinuxConfigDigest(ws.GetLinuxConfigDigest(), sources),
		ContainerImageDigest:  containerDigest,
		BuildEnvDigest:        buildEnvDigest,
		ResolverVersion:       resolverVer,
		Reproducible:          reproducible,
		BuildJobs:             buildJobs,
		MilliCPU:              stepCPU,
		MemoryBytes:           stepMem,
		Inputs:                pinnedInputs,
		RequiredOutputs:       reqOutputs,
		RequiredImages:        reqImages,
		Env:                   extraEnv,
		SolveEntrypoint:       slices.Clone(entrypoints.solve),
		CompileEntrypoint:     slices.Clone(entrypoints.compile),
		AssembleEntrypoint:    slices.Clone(entrypoints.assemble),
		PackageEntrypoint:     slices.Clone(entrypoints.pkg),
		IsolationFloor:        forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return spec, nil
}

// MaterializeResolvedInputs copies every verified pinned source into the
// disposable child Space under os-build/input/<name> without ever writing to
// the parent Space.
func MaterializeResolvedInputs(
	ctx context.Context,
	parentWS world.WorldState,
	child *os_build.ChildSpace,
	resolved *ResolvedWorkspace,
	ts time.Time,
) (map[string]*block.BlockRef, error) {
	// Partition UnixFS sources (handled by ChildSpace.MaterializePinnedInputs) from
	// Git and synthesized override trees materialized directly into child.Engine.
	if child == nil || resolved == nil {
		return nil, errors.Wrap(os_build.ErrInvalidSpec, "child space and resolved workspace are required")
	}
	var unixfsInputs []os_build.PinnedInput
	for _, src := range resolved.Sources {
		if src.Kind == sourceKindUnixFS {
			unixfsInputs = append(unixfsInputs, os_build.PinnedInput{
				Name:      src.Name,
				SourceKey: src.SourceKey,
				RootRef:   src.RootRef,
				Digest:    src.Pin,
			})
		}
	}

	// Materialize UnixFS inputs through ChildSpace's grant-checked copy path.
	materialized := make(map[string]*block.BlockRef, len(resolved.Sources))
	if len(unixfsInputs) > 0 {
		copied, err := child.MaterializePinnedInputs(ctx, parentWS, unixfsInputs, ts)
		if err != nil {
			return nil, err
		}
		for k, ref := range copied {
			materialized[k] = ref
		}
	}

	// Materialize verified Git commits, Git worktrees, and override fragments into child.Engine.
	for _, src := range resolved.Sources {
		if src.Kind == sourceKindUnixFS {
			continue
		}
		ref, err := materializeNonUnixFSSource(ctx, parentWS, child, src, ts)
		if err != nil {
			return nil, err
		}
		materialized[src.Name] = ref
	}
	return materialized, nil
}

// materializeNonUnixFSSource materializes one Git repo commit, Git worktree, or
// synthesized overrides tree into the disposable child Space World.
func materializeNonUnixFSSource(
	ctx context.Context,
	parentWS world.WorldState,
	child *os_build.ChildSpace,
	src ResolvedInput,
	ts time.Time,
) (*block.BlockRef, error) {
	// Dispatch by resolved source kind while enforcing ChildSpacePolicy read grants.
	childKey := "os-build/input/" + src.Name
	switch src.Kind {
	case sourceKindOverrides:
		ref, err := writeFSIntoChildWorld(ctx, child.Engine, childKey, src.OverrideFS, ts)
		if err != nil {
			return nil, errors.Wrapf(err, "materialize override fragments %q", src.Name)
		}
		return ref, nil
	case sourceKindGitRepo:
		if err := child.Policy.AuthorizeRead(src.SourceKey); err != nil {
			return nil, err
		}
		return materializeGitCommitToChild(ctx, parentWS, child.Engine, src.SourceKey, src.Pin, childKey, os_build.IsSkiffOSOverlayInputName(src.Name), ts)
	case sourceKindGitWorktree:
		if err := child.Policy.AuthorizeRead(src.SourceKey); err != nil {
			return nil, err
		}
		if err := child.Policy.AuthorizeRead(src.WorkdirRef.GetObjectKey()); err != nil {
			return nil, err
		}
		return materializeGitWorktreeToChild(ctx, parentWS, child.Engine, src.RootRef, childKey, os_build.IsSkiffOSOverlayInputName(src.Name), ts)
	default:
		return nil, errors.Wrapf(os_build.ErrInvalidSpec, "unsupported resolved source kind %q", src.Kind)
	}
}

// loadSavedWorkspace loads and unmarshals the SkiffOSWorkspace stored at wsKey.
func loadSavedWorkspace(
	ctx context.Context,
	parentWS world.WorldState,
	wsKey string,
) (*os_workspace.SkiffOSWorkspace, error) {
	// Read the saved SkiffOSWorkspace block through os_workspace.ReadWorkspace.
	ws, exists, err := os_workspace.ReadWorkspace(ctx, parentWS, wsKey)
	if err != nil {
		return nil, errors.Wrapf(os_build.ErrInvalidSpec, "read workspace %q: %v", wsKey, err)
	}
	if !exists || ws == nil {
		return nil, errors.Wrapf(os_build.ErrInvalidSpec, "workspace %q not found", wsKey)
	}
	return ws, nil
}

// resolveWorkspaceSources validates every source reference on ws against
// parentWS and returns the deterministic list of verified inputs, read grants,
// and derived sandbox environment variables (such as BR2_EXTERNAL).
func resolveWorkspaceSources(
	ctx context.Context,
	parentWS world.WorldState,
	wsKey string,
	ws *os_workspace.SkiffOSWorkspace,
) ([]ResolvedInput, map[string]struct{}, map[string]string, error) {
	// Collect primary SkiffOS and Buildroot sources with required pins.
	var sources []ResolvedInput
	readKeys := make(map[string]struct{})
	seenPins := make(map[string]string)
	addSource := func(name, rawKey, rawPin string) error {
		// Validate the World key and verify pin consistency on duplicate references.
		key, err := ValidateWorldObjectKey(rawKey)
		if err != nil {
			return err
		}
		src, err := verifyWorldSourcePin(ctx, parentWS, name, key, rawPin)
		if err != nil {
			return err
		}
		if prevPin, dup := seenPins[key]; dup {
			if src.Pin != prevPin {
				return errors.Wrapf(ErrSourcePinMismatch, "duplicate source %q pin %q conflicts with %q", key, src.Pin, prevPin)
			}
			return nil
		}

		// Record the verified pin and authorize both the object key and any worktree workdir key.
		seenPins[key] = src.Pin
		readKeys[key] = struct{}{}
		if src.Kind == sourceKindGitWorktree && src.WorkdirRef != nil && strings.TrimSpace(src.WorkdirRef.GetObjectKey()) != "" {
			readKeys[src.WorkdirRef.GetObjectKey()] = struct{}{}
		}
		sources = append(sources, src)
		return nil
	}

	// Verify top-level SkiffOS and Buildroot pinned source keys.
	if raw := strings.TrimSpace(ws.GetSkiffosSourceKey()); raw != "" {
		if err := addSource("skiffos", raw, ws.GetSkiffosRevision()); err != nil {
			return nil, nil, nil, err
		}
	}
	if raw := strings.TrimSpace(ws.GetBuildrootSourceKey()); raw != "" {
		if err := addSource("buildroot", raw, ws.GetBuildrootRevision()); err != nil {
			return nil, nil, nil, err
		}
	}

	// Verify optional fixed offline downloads snapshot (Advanced) or attach the
	// Space's growing UnixFS downloads cache root when present.
	dlKeyRaw := strings.TrimSpace(ws.GetDownloadsSourceKey())
	dlRevRaw := strings.TrimSpace(ws.GetDownloadsRevision())
	switch EffectiveDownloadsMode(ws) {
	case os_workspace.DownloadsMode_DOWNLOADS_MODE_FIXED_SNAPSHOT:
		if dlKeyRaw != "" {
			dlKey, err := ValidateWorldObjectKey(dlKeyRaw)
			if err != nil {
				return nil, nil, nil, err
			}
			dlSrc, err := verifyDownloadsObject(ctx, parentWS, dlKey, dlRevRaw)
			if err != nil {
				return nil, nil, nil, err
			}
			if prevPin, dup := seenPins[dlKey]; dup && dlSrc.Pin != prevPin {
				return nil, nil, nil, errors.Wrapf(ErrSourcePinMismatch, "duplicate downloads source %q pin %q conflicts with %q", dlKey, dlSrc.Pin, prevPin)
			}
			seenPins[dlKey] = dlSrc.Pin
			readKeys[dlKey] = struct{}{}
			sources = append(sources, dlSrc)
		} else if dlRevRaw != "" {
			return nil, nil, nil, errors.Wrap(ErrUnpinnedSource, "workspace downloads_revision requires downloads_source_key")
		}
	default:
		if dlRevRaw != "" && dlKeyRaw == "" {
			return nil, nil, nil, errors.Wrap(ErrUnpinnedSource, "workspace downloads_revision requires downloads_source_key")
		}
		cacheKey, cerr := resolveDownloadsCacheKey(ctx, parentWS, "", ws.GetDownloadsCacheKey())
		if cerr != nil {
			return nil, nil, nil, cerr
		}
		readKeys[cacheKey] = struct{}{}
		if rootRef, exists, rerr := readDownloadsCacheRoot(ctx, parentWS, cacheKey); rerr == nil && exists && rootRef != nil && !rootRef.GetEmpty() {
			pin := rootRef.MarshalString()
			if prevPin, dup := seenPins[cacheKey]; !dup || prevPin == pin {
				seenPins[cacheKey] = pin
				sources = append(sources, ResolvedInput{
					Name:      "dl",
					SourceKey: cacheKey,
					Kind:      sourceKindUnixFS,
					Pin:       pin,
					RootRef:   rootRef.CloneVT(),
				})
			}
		}
	}

	// Validate and verify every layer source object key and pin.
	for i, layer := range ws.GetLayers() {
		rawKey := strings.TrimSpace(layer.GetSourceObjectKey())
		if rawKey == "" {
			continue
		}
		pin := strings.TrimSpace(layer.GetSourceRevision())
		if pin == "" && rawKey == strings.TrimSpace(ws.GetSkiffosSourceKey()) {
			pin = strings.TrimSpace(ws.GetSkiffosRevision())
		}
		if err := addSource("layer-"+strconv.Itoa(i), rawKey, pin); err != nil {
			return nil, nil, nil, err
		}
	}

	// Validate every pinned UnixFS package tree key stored in the parent Space World.
	for i, rawKey := range ws.GetPackageTrees() {
		trimmed := strings.TrimSpace(rawKey)
		if trimmed == "" {
			continue
		}
		keyPart, pinPart := splitOptionalPin(trimmed)
		key, err := ValidateWorldObjectKey(keyPart)
		if err != nil {
			return nil, nil, nil, err
		}
		src, err := verifyPackageTreeObject(ctx, parentWS, "pkg-tree-"+strconv.Itoa(i), key, pinPart)
		if err != nil {
			return nil, nil, nil, err
		}
		if prevPin, dup := seenPins[key]; dup {
			if src.Pin != prevPin {
				return nil, nil, nil, errors.Wrapf(ErrSourcePinMismatch, "duplicate package tree %q pin %q conflicts with %q", key, src.Pin, prevPin)
			}
			continue
		}
		seenPins[key] = src.Pin
		readKeys[key] = struct{}{}
		sources = append(sources, src)
	}

	// Require at least one verified Space World source before composing /tmp/in/cfg.
	if len(sources) == 0 {
		return nil, nil, nil, errors.Wrap(ErrUnpinnedSource, "workspace declares no pinned Space World sources")
	}
	composed, hasCfg, err := composeWorkspaceConfig(ctx, parentWS, wsKey, ws, sources)
	if err != nil {
		return nil, nil, nil, err
	}
	var extraEnv map[string]string
	if hasCfg {
		sources = append(sources, composed.input)
		if len(composed.externalPaths) > 0 || composed.targetOpt != "" {
			extraEnv = make(map[string]string)
			if len(composed.externalPaths) > 0 {
				extJoined := strings.Join(composed.externalPaths, ":")
				extraEnv["BR2_EXTERNAL"] = extJoined
				extraEnv["SW_BR2_EXTERNAL"] = extJoined
			}
			if composed.targetOpt != "" {
				extraEnv["SW_TARGET_OPT"] = composed.targetOpt
			}
		}
	}
	return sources, readKeys, extraEnv, nil
}

// verifyWorldSourcePin inspects key in parentWS and requires an exact commit
// SHA or BlockRef pin match against pin.
func verifyWorldSourcePin(
	ctx context.Context,
	parentWS world.WorldState,
	inputName string,
	key string,
	rawPin string,
) (ResolvedInput, error) {
	// Require a non-empty, well-formed pin before reading any Space World object.
	pin := strings.TrimSpace(rawPin)
	if pin == "" {
		return ResolvedInput{}, errors.Wrapf(ErrUnpinnedSource, "source %q requires an immutable pin", key)
	}
	if !isCleanPinToken(pin) {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "source %q has malformed pin %q", key, rawPin)
	}

	// Inspect the object's type and root BlockRef in parentWS.
	obj, exists, err := parentWS.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return ResolvedInput{}, errors.Wrapf(err, "lookup source %q", key)
	}
	if !exists || obj == nil {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "source %q not found in Space World", key)
	}
	objType, typeErr := world_types.GetObjectType(ctx, parentWS, key)
	rootRef, _, rootErr := obj.GetRootRef(ctx)
	if typeErr != nil {
		return ResolvedInput{}, errors.Wrapf(typeErr, "read source type %q", key)
	}
	if rootErr != nil {
		return ResolvedInput{}, errors.Wrapf(rootErr, "read source root ref %q", key)
	}

	// Verify the pin according to the concrete Space World object type.
	switch {
	case objType == git_world.GitRepoTypeID:
		normPin, err := verifyGitRepoCommitPin(ctx, parentWS, key, pin)
		if err != nil {
			return ResolvedInput{}, err
		}
		return ResolvedInput{Name: inputName, SourceKey: key, Kind: sourceKindGitRepo, Pin: normPin}, nil
	case objType == git_world.WorktreeTypeID:
		normPin, workdirRef, workdirRoot, err := verifyGitWorktreePin(ctx, parentWS, key, pin)
		if err != nil {
			return ResolvedInput{}, err
		}
		return ResolvedInput{Name: inputName, SourceKey: key, Kind: sourceKindGitWorktree, Pin: normPin, RootRef: workdirRoot, WorkdirRef: workdirRef}, nil
	case isUnixFSObjectType(objType):
		return verifyUnixFSSourcePin(inputName, key, pin, rootRef)
	default:
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "source %q has unsupported type %q", key, objType)
	}
}

// verifyUnixFSSourcePin verifies that rootRef matches pin for a Space UnixFS object.
func verifyUnixFSSourcePin(
	inputName string,
	key string,
	pin string,
	rootRef *bucket.ObjectRef,
) (ResolvedInput, error) {
	// Require rootRef to match a well-formed pin before admitting this UnixFS tree.
	cleanPin, perr := validateBlockRefPin(pin)
	if perr != nil {
		return ResolvedInput{}, errors.Wrapf(perr, "unixfs source %q", key)
	}
	ref := rootRef.GetRootRef()
	canonical, matched := matchBlockRefPin(cleanPin, ref)
	if !matched {
		return ResolvedInput{}, errors.Wrapf(
			ErrSourcePinMismatch,
			"unixfs source %q root %q does not match pin %q",
			key,
			ref.MarshalString(),
			pin,
		)
	}
	return ResolvedInput{Name: inputName, SourceKey: key, Kind: sourceKindUnixFS, Pin: canonical, RootRef: ref}, nil
}

// verifyPackageTreeObject resolves a pinned UnixFS package tree from parentWS,
// requiring both an explicit immutable pin and a UnixFS object type.
func verifyPackageTreeObject(
	ctx context.Context,
	parentWS world.WorldState,
	inputName string,
	key string,
	pin string,
) (ResolvedInput, error) {
	// Require an explicit well-formed immutable revision pin on every package_trees entry.
	cleanPin, perr := validateBlockRefPin(pin)
	if perr != nil {
		return ResolvedInput{}, errors.Wrapf(perr, "package tree %q", key)
	}

	// Require the target World object to be a UnixFS filesystem type.
	objType, err := world_types.GetObjectType(ctx, parentWS, key)
	if err != nil {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "lookup package tree type %q: %v", key, err)
	}
	if !isUnixFSObjectType(objType) {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "package tree %q has non-unixfs type %q", key, objType)
	}

	// Look up the UnixFS object and verify its immutable root BlockRef against pin.
	obj, exists, err := parentWS.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return ResolvedInput{}, errors.Wrapf(err, "lookup package tree %q", key)
	}
	if !exists || obj == nil {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "package tree %q not found", key)
	}
	rootRef, _, rootErr := obj.GetRootRef(ctx)
	if rootErr != nil {
		return ResolvedInput{}, errors.Wrapf(rootErr, "read package tree root ref %q", key)
	}

	// Match the non-empty UnixFS root BlockRef strictly against cleanPin.
	ref := rootRef.GetRootRef()
	if ref == nil || ref.GetEmpty() {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "package tree %q has empty root ref", key)
	}
	matchedPin, matched := matchBlockRefPin(cleanPin, ref)
	if !matched {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "package tree %q root %q != pin %q", key, ref.MarshalString(), cleanPin)
	}
	return ResolvedInput{Name: inputName, SourceKey: key, Kind: sourceKindUnixFS, Pin: matchedPin, RootRef: ref}, nil
}

// verifyGitRepoCommitPin confirms that a 40-char commit SHA exists inside the
// Space World Git Repo stored at key.
func verifyGitRepoCommitPin(ctx context.Context, parentWS world.WorldState, key, pin string) (string, error) {
	// Require a valid 40-hex Git commit SHA before opening the repo.
	normPin := strings.ToLower(strings.TrimSpace(pin))
	if !isHexSHA40(normPin) {
		return "", errors.Wrapf(ErrSourcePinMismatch, "git repo %q pin %q must be a 40-char commit SHA", key, pin)
	}
	_, _, err := git_world.AccessWorldObjectRepo(ctx, parentWS, key, false, nil, nil, nil, func(repo *git.Repository) error {
		commit, cerr := repo.CommitObject(plumbing.NewHash(normPin))
		if cerr != nil {
			return errors.Wrapf(ErrSourcePinMismatch, "commit %s not found in repo %q: %v", normPin, key, cerr)
		}
		if commit.Hash.String() != normPin {
			return errors.Wrapf(ErrSourcePinMismatch, "commit hash %s != %s", commit.Hash.String(), normPin)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return normPin, nil
}

// verifyGitWorktreePin verifies a Space Git Worktree strictly against its
// immutable workdir UnixFS root BlockRef (refusing mutable HEAD commit SHAs),
// matching authoring/bridge commit 502e8cfee9.
func verifyGitWorktreePin(
	ctx context.Context,
	parentWS world.WorldState,
	key string,
	pin string,
) (string, *unixfs_world.UnixfsRef, *block.BlockRef, error) {
	// Resolve the Worktree's backing workdir UnixFS object reference and validate pin syntax.
	cleanPin, perr := validateBlockRefPin(pin)
	if perr != nil {
		return "", nil, nil, errors.Wrapf(perr, "worktree %q", key)
	}
	workdirRef, err := git_world.WorktreeLookupWorkdirRef(ctx, parentWS, key)
	if err != nil {
		return "", nil, nil, errors.Wrapf(err, "lookup workdir ref for %q", key)
	}
	if workdirRef == nil || strings.TrimSpace(workdirRef.GetObjectKey()) == "" {
		return "", nil, nil, errors.Wrapf(ErrSourcePinMismatch, "worktree %q has no checked-out workdir", key)
	}
	workdirKey, err := ValidateWorldObjectKey(workdirRef.GetObjectKey())
	if err != nil {
		return "", nil, nil, errors.Wrapf(err, "worktree %q workdir key", key)
	}

	// Enforce content-addressed UnixFS workdir type before reading its root ref.
	if fsType := workdirRef.GetFsType(); fsType != 0 &&
		fsType != unixfs_world.FSType_FSType_FS_NODE &&
		fsType != unixfs_world.FSType_FSType_FS_OBJECT {
		return "", nil, nil, errors.Wrapf(ErrSourcePinMismatch, "worktree %q workdir %q has non-content-addressed fs type %s", key, workdirKey, fsType.String())
	}
	workdirType, typeErr := world_types.GetObjectType(ctx, parentWS, workdirKey)
	if typeErr != nil {
		return "", nil, nil, errors.Wrapf(typeErr, "read workdir object type %q", workdirKey)
	}
	if !isUnixFSObjectType(workdirType) {
		return "", nil, nil, errors.Wrapf(ErrSourcePinMismatch, "worktree %q workdir %q has non-unixfs type %q", key, workdirKey, workdirType)
	}

	// Read the workdir object's root BlockRef and release its handle on exit.
	workdirObj, exists, err := parentWS.GetObject(ctx, workdirKey)
	defer world.ReleaseObjectState(workdirObj)
	if err != nil {
		return "", nil, nil, errors.Wrapf(err, "lookup workdir object %q", workdirKey)
	}
	if !exists || workdirObj == nil {
		return "", nil, nil, errors.Wrapf(ErrSourcePinMismatch, "workdir object %q missing", workdirKey)
	}
	workdirRootRef, _, rootErr := workdirObj.GetRootRef(ctx)
	if rootErr != nil {
		return "", nil, nil, errors.Wrapf(rootErr, "read workdir root ref %q", workdirKey)
	}

	// Pin strictly against the immutable workdir UnixFS BlockRef, refusing HEAD commit SHAs.
	root := workdirRootRef.GetRootRef()
	if root == nil || root.GetEmpty() {
		return "", nil, nil, errors.Wrapf(ErrSourcePinMismatch, "worktree %q workdir %q has empty root", key, workdirKey)
	}
	canonical, ok := matchBlockRefPin(cleanPin, root)
	if !ok {
		return "", nil, nil, errors.Wrapf(
			ErrSourcePinMismatch,
			"worktree %q workdir root %q does not match pin %q (Git worktrees must pin the immutable workdir root ref)",
			key,
			root.MarshalString(),
			pin,
		)
	}
	return canonical, workdirRef, root.CloneVT(), nil
}

// materializeGitCommitToChild streams the exact pinned Git commit tree from
// parentWS into dstEngine under dstKey as an immutable UnixFS tree.
func materializeGitCommitToChild(
	ctx context.Context,
	parentWS world.WorldState,
	dstEngine world.Engine,
	repoKey string,
	commitSHA string,
	dstKey string,
	skiffOverlay bool,
	ts time.Time,
) (*block.BlockRef, error) {
	// Open the parent Space Git Repo read-only and copy commitSHA's tree into dstEngine.
	var dstRoot *block.BlockRef
	_, _, err := git_world.AccessWorldObjectRepo(ctx, parentWS, repoKey, false, nil, nil, nil, func(repo *git.Repository) error {
		// Load the verified commit and its root tree.
		commit, cerr := repo.CommitObject(plumbing.NewHash(commitSHA))
		if cerr != nil {
			return errors.Wrapf(ErrSourcePinMismatch, "commit %s not found: %v", commitSHA, cerr)
		}
		tree, terr := commit.Tree()
		if terr != nil {
			return errors.Wrapf(terr, "load git tree for %s", commitSHA)
		}

		// Stream the commit tree into dstEngine via UnixFS without touching host disk.
		gitFS := unixfs_git.NewGitFSCursor(repo.Storer, tree, "")
		handle, herr := unixfs.NewFSHandle(gitFS)
		if herr != nil {
			gitFS.Release()
			return errors.Wrap(herr, "open git tree handle")
		}
		defer handle.Release()
		var werr error
		if skiffOverlay {
			dstRoot, werr = os_build.StoreSkiffOSSourceUnixFSHandleForSandbox(ctx, dstEngine, dstKey, handle, ts)
		} else {
			dstRoot, werr = os_build.StoreUnixFSHandleAsWorldObject(ctx, dstEngine, dstKey, handle, ts)
		}
		return werr
	})
	if err != nil {
		return nil, err
	}
	return dstRoot, nil
}

// materializeGitWorktreeToChild streams a verified Git Worktree's immutable
// pinned workdir UnixFS root BlockRef into dstEngine under dstKey without
// following mutable object heads.
func materializeGitWorktreeToChild(
	ctx context.Context,
	parentWS world.WorldState,
	dstEngine world.Engine,
	workdirRoot *block.BlockRef,
	dstKey string,
	skiffOverlay bool,
	ts time.Time,
) (*block.BlockRef, error) {
	// Open the exact verified immutable workdir root BlockRef read-only and write into dstEngine.
	if workdirRoot == nil || workdirRoot.GetEmpty() {
		return nil, errors.Wrap(ErrSourcePinMismatch, "worktree immutable root ref is empty")
	}
	var dstRoot *block.BlockRef
	err := parentWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Mount the content-addressed workdir root ref and stream it into dstEngine.
		srcCs := cs.Clone()
		srcCs.SetRootRef(workdirRoot)
		srcFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, srcCs, nil)
		defer srcFS.Release()
		handle, herr := unixfs.NewFSHandle(srcFS)
		if herr != nil {
			return herr
		}
		defer handle.Release()

		// Stream the immutable UnixFS directory tree into dstEngine under dstKey.
		var werr error
		if skiffOverlay {
			dstRoot, werr = os_build.StoreSkiffOSSourceUnixFSHandleForSandbox(ctx, dstEngine, dstKey, handle, ts)
		} else {
			dstRoot, werr = os_build.StoreUnixFSHandleAsWorldObject(ctx, dstEngine, dstKey, handle, ts)
		}
		return werr
	})
	if err != nil {
		return nil, err
	}
	return dstRoot, nil
}

// addMapFSParentDirs ensures every ancestor directory of relPath exists in mfs
// with writable 0o755 permissions so UnixFS checkout can create nested files.
func addMapFSParentDirs(mfs fstest.MapFS, relPath string) {
	parts := strings.Split(relPath, "/")
	for i := 1; i < len(parts); i++ {
		dir := strings.Join(parts[:i], "/")
		if _, exists := mfs[dir]; !exists {
			mfs[dir] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
		}
	}
}

// writeFSIntoChildWorld creates or updates objKey in childEngine with the
// UnixFS directory tree imported from srcFS, preserving safe relative symlinks.
func writeFSIntoChildWorld(
	ctx context.Context,
	childEngine world.Engine,
	objKey string,
	srcFS fs.FS,
	ts time.Time,
) (*block.BlockRef, error) {
	return os_build.StoreFSAsWorldObject(ctx, childEngine, objKey, srcFS, ts)
}

// matchBlockRefPin checks whether pin matches ref's canonical string or hex digest.
func matchBlockRefPin(pin string, ref *block.BlockRef) (string, bool) {
	// Match canonical BlockRef string first, then raw hex hash digest.
	trimmed := strings.TrimSpace(pin)
	if trimmed == "" || ref == nil || ref.GetEmpty() {
		return "", false
	}
	canonical := ref.MarshalString()
	if trimmed == canonical {
		return canonical, true
	}
	if digest := hex.EncodeToString(ref.GetHash().MarshalDigest()); digest != "" && strings.EqualFold(trimmed, digest) {
		return canonical, true
	}
	return "", false
}

// splitOptionalPin separates "<key>@<pin>" into key and pin, or returns (raw, "").
func splitOptionalPin(raw string) (string, string) {
	if idx := strings.LastIndex(raw, "@"); idx >= 0 {
		return strings.TrimSpace(raw[:idx]), strings.TrimSpace(raw[idx+1:])
	}
	return strings.TrimSpace(raw), ""
}

// isUnixFSObjectType reports whether objType names a content-addressed Space
// World UnixFS tree type, rejecting live FSHostVolume objects.
func isUnixFSObjectType(objType string) bool {
	if objType == "" {
		return false
	}
	fsType, err := unixfs_world.TypeIDToFSType(objType)
	return err == nil && (fsType == unixfs_world.FSType_FSType_FS_NODE || fsType == unixfs_world.FSType_FSType_FS_OBJECT)
}

// isCleanPinToken reports whether s is a non-empty pin token free of
// whitespace, control characters, path separators, and ref delimiters.
func isCleanPinToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if b <= 0x20 || b >= 0x7f || b == '/' || b == '\\' || b == '@' {
			return false
		}
	}
	return true
}

// isHexDigestPin reports whether s is an even-length hexadecimal hash digest
// of at least 32 hex characters (128 bits).
func isHexDigestPin(s string) bool {
	if len(s) < 32 || len(s)%2 != 0 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// validateBlockRefPin rejects empty, whitespace/control-contaminated, or
// syntactically malformed UnixFS BlockRef/hex-digest pins before storage access.
func validateBlockRefPin(raw string) (string, error) {
	// Reject empty pins, whitespace, control characters, and path/ref delimiters.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.Wrap(ErrUnpinnedSource, "immutable UnixFS pin is required")
	}
	if !isCleanPinToken(trimmed) {
		return "", errors.Wrapf(ErrSourcePinMismatch, "malformed UnixFS pin %q", raw)
	}

	// Accept either a valid non-empty base58 BlockRef or a hex hash digest.
	if ref, err := block.UnmarshalBlockRefB58(trimmed); err == nil && ref != nil && ref.Validate(false) == nil {
		return trimmed, nil
	}
	if isHexDigestPin(trimmed) {
		return trimmed, nil
	}
	return "", errors.Wrapf(ErrSourcePinMismatch, "malformed UnixFS pin %q", raw)
}

// isHexSHA40 reports whether s is a 40-character hexadecimal Git commit SHA.
func isHexSHA40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// cleanRequiredOutputs deduplicates and trims required relative artifact paths.
func cleanRequiredOutputs(raw []string) []string {
	// Skip allocation when no required outputs were declared.
	if len(raw) == 0 {
		return nil
	}

	// Normalize, deduplicate, and sort required relative artifact paths.
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, p := range raw {
		trimmed := strings.TrimPrefix(strings.TrimSpace(p), "/")
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	slices.Sort(out)
	return out
}

const (
	// minKernelImageBytes rejects truncated or header-only kernel stubs while
	// permitting compact real and offline-sandbox test kernel images.
	minKernelImageBytes = 1024
	// minArchiveImageBytes rejects tiny 6-byte magic-only stubs ("070701") by
	// enforcing a full 512-byte archive block floor.
	minArchiveImageBytes = 512
	// minELFImageBytes enforces at least a 64-byte ELF64 header floor.
	minELFImageBytes = 64
)

// defaultRequiredOutputs returns sorted board-aware primary kernel and rootfs
// output paths enforced when PlanBuildRequest.RequiredOutputs is empty.
func defaultRequiredOutputs(ws *os_workspace.SkiffOSWorkspace) []string {
	// Prefer explicit SystemSources.TargetArch when configured on the workspace.
	if ws != nil {
		arch := strings.ToLower(strings.TrimSpace(ws.GetSystemSources().GetTargetArch()))
		switch arch {
		case "arm64", "aarch64", "riscv64", "riscv":
			return []string{"Image", "rootfs.cpio"}
		case "armhf", "arm", "armv7", "armv6":
			return []string{"rootfs.cpio", "zImage"}
		case "amd64", "x86_64", "x86", "i386", "i686":
			return []string{"bzImage", "rootfs.cpio"}
		}

		// Fall back to board naming and boot protocol for non-x86 targets so
		// ARM64, RISC-V, and ARM32 boards never hardcode x86 bzImage.
		board := strings.ToLower(strings.TrimSpace(ws.GetBoard()))
		if isARM32Board(board) {
			return []string{"rootfs.cpio", "zImage"}
		}
		if isARM64OrRISCVBoard(board) {
			return []string{"Image", "rootfs.cpio"}
		}
		bootProto := strings.ToLower(strings.TrimSpace(ws.GetSystemSources().GetBootProtocol()))
		if bootProto == "rpi_firmware" || bootProto == "uboot" {
			return []string{"Image", "rootfs.cpio"}
		}
	}
	return []string{"bzImage", "rootfs.cpio"}
}

// isARM32Board reports whether board names a 32-bit ARM target whose Linux
// kernel image is zImage rather than bzImage or ARM64 Image.
func isARM32Board(board string) bool {
	// Match well-known 32-bit Raspberry Pi, BeagleBone, and armhf board names.
	for _, token := range []string{
		"pi/0", "pi/1", "pi/2",
		"raspberrypi0", "raspberrypi1", "raspberrypi2",
		"armv7", "armhf", "beaglebone", "odroid/xu",
	} {
		if strings.Contains(board, token) {
			return true
		}
	}
	return false
}

// isARM64OrRISCVBoard reports whether board names an ARM64 or RISC-V target
// whose uncompressed Linux kernel image is Image rather than x86 bzImage.
func isARM64OrRISCVBoard(board string) bool {
	// Match well-known ARM64 and RISC-V SkiffOS and QEMU board names.
	for _, token := range []string{
		"pi/3", "pi/4", "pi/5",
		"raspberrypi3", "raspberrypi4", "raspberrypi5",
		"arm64", "aarch64", "riscv",
		"jetson", "odroid/", "rock", "pine", "apple/",
		"coral/", "orangepi", "radxa", "starfive", "sifive",
	} {
		if strings.Contains(board, token) {
			return true
		}
	}
	return false
}

// deriveImageRequirements maps required output paths to os_build binary
// header checks and non-stub byte floors so stub or corrupt artifacts never
// pass terminal verification live or after reconnect.
func deriveImageRequirements(reqOutputs []string) []os_build.ImageRequirement {
	// Skip when no required output paths were declared.
	if len(reqOutputs) == 0 {
		return nil
	}

	// Assign binary header checks and realistic minimum byte floors per artifact type.
	reqs := make([]os_build.ImageRequirement, 0, len(reqOutputs))
	for _, p := range reqOutputs {
		lower := strings.ToLower(p)
		switch {
		case lower == "bzimage" || strings.HasSuffix(lower, "/bzimage"):
			reqs = append(reqs, os_build.ImageRequirement{
				Path:     p,
				Format:   os_build.ImageFormatLinuxBzImage,
				MinBytes: minKernelImageBytes,
			})
		case lower == "image" || strings.HasSuffix(lower, "/image") ||
			lower == "zimage" || strings.HasSuffix(lower, "/zimage") ||
			lower == "uimage" || strings.HasSuffix(lower, "/uimage") ||
			lower == "vmlinux" || strings.HasSuffix(lower, "/vmlinux"):
			reqs = append(reqs, os_build.ImageRequirement{
				Path:     p,
				Format:   os_build.ImageFormatAny,
				MinBytes: minKernelImageBytes,
			})
		case strings.HasSuffix(lower, ".cpio") ||
			strings.HasSuffix(lower, ".tar") ||
			strings.HasSuffix(lower, ".gz") ||
			strings.HasSuffix(lower, ".xz") ||
			strings.HasSuffix(lower, ".lz4") ||
			strings.HasSuffix(lower, ".ext2") ||
			strings.HasSuffix(lower, ".ext4"):
			reqs = append(reqs, os_build.ImageRequirement{
				Path:     p,
				Format:   os_build.ImageFormatArchive,
				MinBytes: minArchiveImageBytes,
			})
		case strings.HasPrefix(lower, "bin/") || strings.HasSuffix(lower, ".elf"):
			reqs = append(reqs, os_build.ImageRequirement{
				Path:     p,
				Format:   os_build.ImageFormatELF,
				MinBytes: minELFImageBytes,
			})
		default:
			reqs = append(reqs, os_build.ImageRequirement{
				Path:     p,
				Format:   os_build.ImageFormatAny,
				MinBytes: 1,
			})
		}
	}
	return reqs
}

// buildEntrypoints groups optional per-step sandbox entrypoints configured on Service.
type buildEntrypoints struct {
	solve    []string
	compile  []string
	assemble []string
	pkg      []string
}

// verifyDownloadsObject verifies that key in parentWS is a Space World UnixFS
// tree whose immutable root BlockRef matches rawPin, returning a "dl" input
// mounted read-only at /tmp/in/dl.
func verifyDownloadsObject(
	ctx context.Context,
	parentWS world.WorldState,
	key string,
	rawPin string,
) (ResolvedInput, error) {
	// Require a non-empty, well-formed immutable pin before inspecting parentWS.
	pin, perr := validateBlockRefPin(rawPin)
	if perr != nil {
		return ResolvedInput{}, errors.Wrapf(perr, "downloads source %q", key)
	}

	// Look up the downloads object and enforce UnixFS object type.
	obj, exists, err := parentWS.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return ResolvedInput{}, errors.Wrapf(err, "lookup downloads source %q", key)
	}
	if !exists || obj == nil {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "downloads source %q not found in Space World", key)
	}
	objType, typeErr := world_types.GetObjectType(ctx, parentWS, key)
	if typeErr != nil {
		return ResolvedInput{}, errors.Wrapf(typeErr, "read downloads source type %q", key)
	}
	if !isUnixFSObjectType(objType) {
		return ResolvedInput{}, errors.Wrapf(ErrSourcePinMismatch, "downloads source %q has non-unixfs type %q", key, objType)
	}

	// Verify the immutable UnixFS root BlockRef matches pin.
	rootRef, _, rootErr := obj.GetRootRef(ctx)
	if rootErr != nil {
		return ResolvedInput{}, errors.Wrapf(rootErr, "read downloads source root ref %q", key)
	}
	return verifyUnixFSSourcePin("dl", key, pin, rootRef)
}

// deriveStepResources derives bounded step CPU, memory, and make -j job counts
// from mode and dev's declared capacity without starving compiles at 512 MiB or
// exceeding the Worker's admission envelope.
func deriveStepResources(mode os_build.BuildMode, dev *ApprovedDevice) (uint64, uint64, int) {
	// Start from the approved Device's effective Worker capacity.
	workerCPU, workerMem := effectiveWorkerCapacity(dev)
	stepCPU := workerCPU
	stepMem := min(workerMem, uint64(defaultWholeBuildMemoryCap))

	// Scope concurrent graph package tasks to a bounded slice of Worker capacity.
	if mode == os_build.BuildModeGraph {
		stepCPU = min(workerCPU, uint64(defaultGraphPackageMilliCPU))
		stepMem = min(workerMem, uint64(defaultGraphPackageMemoryBytes))
	}
	if stepCPU == 0 {
		stepCPU = minBuildMilliCPU
	}
	jobs := int(stepCPU / 1000)
	if jobs < 1 {
		jobs = 1
	}
	if jobs > defaultMaxBuildJobs {
		jobs = defaultMaxBuildJobs
	}
	return stepCPU, stepMem, jobs
}

// applyApprovedDeviceResources scales spec's CPU, memory, and make parallelism
// to match dev's approved Worker capacity.
func applyApprovedDeviceResources(spec *os_build.BuildSpec, dev *ApprovedDevice) {
	// Skip when spec is nil; otherwise apply mode-scoped capacity from dev.
	if spec == nil {
		return
	}
	stepCPU, stepMem, buildJobs := deriveStepResources(spec.Mode, dev)
	spec.MilliCPU = stepCPU
	spec.MemoryBytes = stepMem
	spec.BuildJobs = buildJobs
}

// extractComposedBuildrootConfig returns the composed buildroot.config (or
// .config) bytes from sources' synthesized "cfg" input, or nil when absent.
func extractComposedBuildrootConfig(sources []ResolvedInput) []byte {
	// Locate the composed "cfg" OverrideFS input and read its Buildroot config file.
	for _, src := range sources {
		if src.Name != "cfg" || src.OverrideFS == nil {
			continue
		}
		if f := src.OverrideFS["buildroot.config"]; f != nil && len(f.Data) > 0 {
			return slices.Clone(f.Data)
		}
		if f := src.OverrideFS[".config"]; f != nil && len(f.Data) > 0 {
			return slices.Clone(f.Data)
		}
	}
	return nil
}

// configEnablesReproducible reports whether the composed Buildroot config
// explicitly enables BR2_REPRODUCIBLE=y.
func configEnablesReproducible(sources []ResolvedInput) bool {
	// Scan lines of the composed buildroot.config for an exact BR2_REPRODUCIBLE=y assignment.
	raw := extractComposedBuildrootConfig(sources)
	for line := range strings.Lines(string(raw)) {
		if strings.TrimSpace(line) == "BR2_REPRODUCIBLE=y" {
			return true
		}
	}
	return false
}

// collectComposedCfgKernelFiles extracts pinned Linux kernel config file bytes
// (linux.fragment, linux.config, and any /tmp/in/cfg/* path referenced by
// BR2_LINUX_KERNEL_* symbols in rawBuildrootConfig) from the composed cfg input.
func collectComposedCfgKernelFiles(sources []ResolvedInput, rawBuildrootConfig []byte) map[string][]byte {
	// Locate the composed "cfg" OverrideFS input.
	var cfgFS fstest.MapFS
	for _, src := range sources {
		if src.Name == "cfg" && src.OverrideFS != nil {
			cfgFS = src.OverrideFS
			break
		}
	}
	if cfgFS == nil {
		return nil
	}

	// Capture linux.fragment, linux.config, and any /tmp/in/cfg/* kernel config references.
	files := make(map[string][]byte)
	for _, name := range []string{"linux.fragment", "linux.config"} {
		if f := cfgFS[name]; f != nil {
			files["cfg/"+name] = slices.Clone(f.Data)
		}
	}
	for _, refPath := range os_build.ExtractKernelConfigPaths(rawBuildrootConfig) {
		rel, ok := strings.CutPrefix(refPath, "/tmp/in/cfg/")
		if !ok {
			continue
		}
		cleaned := strings.TrimPrefix(path.Clean("/"+rel), "/")
		if cleaned == "" || cleaned == "." || strings.Contains(cleaned, "..") {
			continue
		}
		if f := cfgFS[cleaned]; f != nil {
			files["cfg/"+cleaned] = slices.Clone(f.Data)
		}
	}
	if len(files) == 0 {
		return nil
	}
	return files
}

// deriveSpecLinuxConfigDigest computes the authoritative BuildSpec.LinuxConfigDigest
// from any explicit workspace digest pin and all composed cfg kernel config files.
func deriveSpecLinuxConfigDigest(wsLinuxConfigDigest string, sources []ResolvedInput) string {
	// Preserve the workspace pin verbatim when cfg carries no kernel config files.
	trimmed := strings.TrimSpace(wsLinuxConfigDigest)
	files := collectComposedCfgKernelFiles(sources, extractComposedBuildrootConfig(sources))
	if len(files) == 0 {
		return trimmed
	}

	// Hash the explicit workspace pin alongside actual pinned kernel config bytes.
	return os_build.HashKernelConfigInputs(os_build.KernelConfigInputs{
		LinuxConfigDigest: trimmed,
		Files:             files,
	})
}

// collectGraphKernelConfigPin derives PackageConfigDigests["linux"] from actual
// pinned kernel config files across cfg and all referenced Buildroot/SkiffOS
// inputs plus explicit LinuxConfigDigest and LinuxRevision pins.
func collectGraphKernelConfigPin(
	ctx context.Context,
	parentWS world.WorldState,
	childWS world.WorldState,
	resolved *ResolvedWorkspace,
	materialized map[string]*block.BlockRef,
	resolvedConfig []byte,
	out *graphScopedInputs,
) error {
	// Collect composed cfg kernel files and fall back to materialized child cfg when needed.
	effectiveCfg := resolvedConfig
	if len(effectiveCfg) == 0 {
		effectiveCfg = extractComposedBuildrootConfig(resolved.Sources)
	}
	files := collectComposedCfgKernelFiles(resolved.Sources, effectiveCfg)
	if files == nil {
		files = make(map[string][]byte)
	}
	if cfgRef := materialized["cfg"]; cfgRef != nil && !cfgRef.GetEmpty() && childWS != nil {
		for _, name := range []string{"linux.fragment", "linux.config"} {
			if _, exists := files["cfg/"+name]; exists {
				continue
			}
			dig, err := lookupKernelFileDigestInWorld(ctx, childWS, cfgRef, name, true)
			if err != nil {
				return err
			}
			if dig != "" {
				files["cfg/"+name] = []byte("sha256:" + dig)
			}
		}
	}

	// Resolve every /tmp/in/<input>/<rel> kernel config path declared in effectiveCfg.
	for _, refPath := range os_build.ExtractKernelConfigPaths(effectiveCfg) {
		rest, ok := strings.CutPrefix(refPath, "/tmp/in/")
		if !ok {
			continue
		}
		inputName, rel, ok := strings.Cut(rest, "/")
		if !ok || strings.TrimSpace(inputName) == "" {
			continue
		}
		cleaned := strings.TrimPrefix(path.Clean("/"+rel), "/")
		if cleaned == "" || cleaned == "." || strings.Contains(cleaned, "..") {
			continue
		}
		key := inputName + "/" + cleaned
		if _, exists := files[key]; exists {
			continue
		}
		if pRef := findResolvedSourceRootRef(resolved.Sources, inputName); pRef != nil && parentWS != nil {
			dig, err := lookupKernelFileDigestInWorld(ctx, parentWS, pRef, cleaned, false)
			if err != nil {
				return err
			}
			if dig != "" {
				files[key] = []byte("ref:" + dig)
				continue
			}
		}
		if cRef := materialized[inputName]; cRef != nil && !cRef.GetEmpty() && childWS != nil {
			dig, err := lookupKernelFileDigestInWorld(ctx, childWS, cRef, cleaned, true)
			if err != nil {
				return err
			}
			if dig != "" {
				files[key] = []byte("sha256:" + dig)
			}
		}
	}

	// Hash all collected kernel inputs into basePins.PackageConfigDigests["linux"].
	kernelDigest := os_build.HashKernelConfigInputs(os_build.KernelConfigInputs{
		LinuxConfigDigest: resolved.Spec.LinuxConfigDigest,
		LinuxRevision:     resolved.Spec.LinuxRevision,
		Files:             files,
	})
	if kernelDigest == "" {
		return nil
	}
	if out.basePins.PackageConfigDigests == nil {
		out.basePins.PackageConfigDigests = make(map[string]string)
	}
	out.basePins.PackageConfigDigests["linux"] = kernelDigest
	out.hasExtraPins = true
	return nil
}

// lookupKernelFileDigestInWorld returns the immutable BlockRef string (when
// hashContent is false) or content SHA-256 hex digest (when hashContent is true)
// for relPath inside rootRef in ws, or "" when absent.
func lookupKernelFileDigestInWorld(
	ctx context.Context,
	ws world.WorldState,
	rootRef *block.BlockRef,
	relPath string,
	hashContent bool,
) (string, error) {
	// Open the root FSTree once and look up relPath via findDigestInTrees.
	var digest string
	err := ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open rootRef as an FSTree and compute the file digest when present.
		_, bcs := cs.BuildTransactionAtRef(nil, rootRef)
		tree, terr := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if terr != nil {
			return nil
		}
		digest = findDigestInTrees(ctx, []*unixfs_block.FSTree{tree}, relPath, hashContent)
		return nil
	})
	if err != nil {
		return "", errors.Wrapf(err, "lookup kernel config file %q", relPath)
	}
	return digest, nil
}

// graphScopedInputs holds per-package and assembly scoped inputs and enriched
// BuildPins computed for a graph-mode PlanBuild.
type graphScopedInputs struct {
	basePins         *os_build_showinfo.BuildPins
	hasExtraPins     bool
	skipPkgBase      map[string]struct{}
	pkgInputs        map[string][]os_build.PinnedInput
	pkgMat           map[string]map[string]*block.BlockRef
	skipAssembleBase map[string]struct{}
	assembleInputs   []os_build.PinnedInput
	assembleMat      map[string]*block.BlockRef
}

// prepareGraphScopedInputs inspects pinned Space World UnixFS trees to
// collect Space-stable package patch/hash/source content digests, slice
// per-package offline dl inputs when /tmp/in/dl is pinned, and materialize an
// olddefconfig-resolved cfg input when SandboxShowInfoEvaluator produced one.
func prepareGraphScopedInputs(
	ctx context.Context,
	parentWS world.WorldState,
	child *os_build.ChildSpace,
	resolved *ResolvedWorkspace,
	materialized map[string]*block.BlockRef,
	graph *os_build_showinfo.PackageGraph,
	resolvedConfig []byte,
	fromOldDefConfig bool,
	ts time.Time,
) (*graphScopedInputs, error) {
	// Clone base BuildPins so package-level digests can be attached without mutating resolved.Pins.
	basePins := &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   resolved.Pins.GlobalConfigDigest,
		BuildrootRevision:    resolved.Pins.BuildrootRevision,
		SkiffOSRevision:      resolved.Pins.SkiffOSRevision,
		ContainerImageDigest: resolved.Pins.ContainerImageDigest,
		BuildEnvDigest:       resolved.Pins.BuildEnvDigest,
		ResolverVersion:      resolved.Pins.ResolverVersion,
		PackageConfigDigests: maps.Clone(resolved.Pins.PackageConfigDigests),
		PatchDigests:         maps.Clone(resolved.Pins.PatchDigests),
		HashFileDigests:      maps.Clone(resolved.Pins.HashFileDigests),
		SourceDigests:        maps.Clone(resolved.Pins.SourceDigests),
	}
	out := &graphScopedInputs{basePins: basePins}

	// Collect Space-stable patch and hash file digests without copying archive payloads.
	if err := collectGraphSourceTreeDigests(ctx, parentWS, child.WorldState, resolved, materialized, graph, out); err != nil {
		return nil, err
	}

	// Fold actual pinned Linux kernel config files and pins into PackageConfigDigests["linux"].
	if err := collectGraphKernelConfigPin(ctx, parentWS, child.WorldState, resolved, materialized, resolvedConfig, out); err != nil {
		return nil, err
	}

	// Slice per-package offline download trees via zero-copy UnixFS refs when "dl" is pinned.
	if dlRef := materialized["dl"]; dlRef != nil && !dlRef.GetEmpty() {
		parentDLRef := findResolvedSourceRootRef(resolved.Sources, "dl")
		if err := sliceGraphPackageDownloads(ctx, parentWS, parentDLRef, child.Engine, dlRef, graph, ts, out); err != nil {
			return nil, err
		}
	}

	// Materialize olddefconfig-normalized buildroot.config into scoped cfg inputs when available.
	if fromOldDefConfig && len(resolvedConfig) > 0 {
		if err := attachResolvedGraphConfigInput(ctx, child.Engine, resolved, graph, resolvedConfig, ts, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// findResolvedSourceRootRef returns the parent Space immutable RootRef for the
// named resolved input, or nil when absent.
func findResolvedSourceRootRef(sources []ResolvedInput, name string) *block.BlockRef {
	for _, src := range sources {
		if src.Name == name && src.RootRef != nil && !src.RootRef.GetEmpty() {
			return src.RootRef
		}
	}
	return nil
}

// collectGraphSourceTreeDigests records Space-stable digests for package patch
// and hash files from parent Space immutable UnixFS roots (or content SHA-256
// from childWS when the source was materialized from a Git commit).
func collectGraphSourceTreeDigests(
	ctx context.Context,
	parentWS world.WorldState,
	childWS world.WorldState,
	resolved *ResolvedWorkspace,
	materialized map[string]*block.BlockRef,
	graph *os_build_showinfo.PackageGraph,
	out *graphScopedInputs,
) error {
	// Partition buildroot/skiffos sources into parent UnixFS roots vs child-only Git trees.
	if graph == nil {
		return nil
	}
	var parentRoots []*block.BlockRef
	var childGitRoots []*block.BlockRef
	for _, name := range []string{"buildroot", "skiffos"} {
		if pRef := findResolvedSourceRootRef(resolved.Sources, name); pRef != nil && parentWS != nil {
			parentRoots = append(parentRoots, pRef)
			continue
		}
		if cRef := materialized[name]; cRef != nil && !cRef.GetEmpty() && childWS != nil {
			childGitRoots = append(childGitRoots, cRef)
		}
	}

	// Look up Space-stable parent BlockRef digests without reading file payloads.
	if len(parentRoots) > 0 {
		if err := recordTreeDigestsFromWorld(ctx, parentWS, parentRoots, graph, out, false); err != nil {
			return err
		}
	}

	// Hash raw content bytes for Git-materialized trees so digests stay stable across child Spaces.
	if len(childGitRoots) > 0 {
		if err := recordTreeDigestsFromWorld(ctx, childWS, childGitRoots, graph, out, true); err != nil {
			return err
		}
	}
	return nil
}

// recordTreeDigestsFromWorld records patch and hash file digests from roots in ws.
// When hashContent is false, the immutable parent BlockRef string is used directly;
// when true, the file's raw payload SHA-256 hex digest is computed.
func recordTreeDigestsFromWorld(
	ctx context.Context,
	ws world.WorldState,
	roots []*block.BlockRef,
	graph *os_build_showinfo.PackageGraph,
	out *graphScopedInputs,
	hashContent bool,
) error {
	return ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open each root FSTree once before scanning package metadata.
		trees := make([]*unixfs_block.FSTree, 0, len(roots)+1)
		for _, ref := range roots {
			_, bcs := cs.BuildTransactionAtRef(nil, ref)
			tree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
			if err != nil {
				continue
			}
			trees = append(trees, tree)
			if brSub, _, lerr := lookupUnixFSPath(tree, "buildroot"); lerr == nil && brSub != nil {
				trees = append(trees, brSub)
			}
		}

		// Record matched patch and hash file digests into basePins.
		for _, pkgName := range graph.Order {
			node := graph.Nodes[pkgName]
			if node == nil {
				continue
			}
			for _, p := range node.Patches {
				if out.basePins.PatchDigests[p] != "" {
					continue
				}
				if dig := findDigestInTrees(ctx, trees, p, hashContent); dig != "" {
					if out.basePins.PatchDigests == nil {
						out.basePins.PatchDigests = make(map[string]string)
					}
					out.basePins.PatchDigests[p] = dig
					out.hasExtraPins = true
				}
			}
			for _, h := range node.Hashes {
				if out.basePins.HashFileDigests[h] != "" {
					continue
				}
				if dig := findDigestInTrees(ctx, trees, h, hashContent); dig != "" {
					if out.basePins.HashFileDigests == nil {
						out.basePins.HashFileDigests = make(map[string]string)
					}
					out.basePins.HashFileDigests[h] = dig
					out.hasExtraPins = true
				}
			}
		}
		return nil
	})
}

// sliceGraphPackageDownloads builds per-package UnixFS "dl" trees inside one
// child Space transaction referencing only each package's declared archives,
// populates Space-stable BuildPins.SourceDigests from parentWS, and omits the
// monolithic "dl" tree from package and assembly base inputs.
func sliceGraphPackageDownloads(
	ctx context.Context,
	parentWS world.WorldState,
	parentDLRef *block.BlockRef,
	childEngine world.Engine,
	childDLRef *block.BlockRef,
	graph *os_build_showinfo.PackageGraph,
	ts time.Time,
	out *graphScopedInputs,
) error {
	// Skip the monolithic "dl" mount on package and assembly steps once scoped slicing is active.
	if out.skipPkgBase == nil {
		out.skipPkgBase = make(map[string]struct{})
	}
	out.skipPkgBase["dl"] = struct{}{}
	if out.skipAssembleBase == nil {
		out.skipAssembleBase = make(map[string]struct{})
	}
	out.skipAssembleBase["dl"] = struct{}{}

	// Collect Space-stable archive digests from the immutable parent Space "dl" root first.
	parentDigests, err := collectParentDownloadDigests(ctx, parentWS, parentDLRef, graph)
	if err != nil {
		return err
	}

	// Slice every package's declared downloads by reference in one child transaction.
	pbTS := timestamp.New(ts)
	return world.ExecTransaction(ctx, childEngine, true, func(ctx context.Context, ws world.WorldState) error {
		// Open the materialized read-only "dl" root tree in child WorldState.
		var dlTree *unixfs_block.FSTree
		if err := ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
			_, bcs := cs.BuildTransactionAtRef(nil, childDLRef)
			var terr error
			dlTree, terr = unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
			return terr
		}); err != nil {
			return errors.Wrap(err, "open materialized dl unixfs tree")
		}

		// Resolve each package's required archives and create deduplicated sliced UnixFS objects.
		type matchedDownload struct {
			relPath      string
			stableDigest string
			dirent       *unixfs_block.Dirent
		}
		sliceRefs := make(map[string]*block.BlockRef)
		for _, pkgName := range graph.Order {
			node := graph.Nodes[pkgName]
			if node == nil || len(node.Downloads) == 0 {
				continue
			}
			matched := make([]matchedDownload, 0, len(node.Downloads))
			h := sha256.New()
			for _, dl := range node.Downloads {
				relPath, dirent, ok := findDownloadInTree(dlTree, node, dl.Source)
				if !ok {
					return errors.Wrapf(
						ErrSourcePinMismatch,
						"pinned offline downloads tree is missing archive %q required by package %q",
						dl.Source,
						pkgName,
					)
				}
				stableDig := parentDigests[dl.Source]
				if stableDig == "" {
					stableDig = dirent.GetNodeRef().MarshalString()
				}
				if out.basePins.SourceDigests == nil {
					out.basePins.SourceDigests = make(map[string]string)
				}
				out.basePins.SourceDigests[dl.Source] = stableDig
				out.hasExtraPins = true
				matched = append(matched, matchedDownload{
					relPath:      relPath,
					stableDigest: stableDig,
					dirent:       dirent,
				})
			}

			// Compute a deterministic content digest over sorted package downloads.
			slices.SortFunc(matched, func(a, b matchedDownload) int {
				return strings.Compare(a.relPath, b.relPath)
			})
			for _, item := range matched {
				_, _ = h.Write([]byte(item.relPath + "|" + item.stableDigest + "\x00"))
			}

			// Create or reuse the content-addressed sliced UnixFS object for this archive set.
			sliceDigest := hex.EncodeToString(h.Sum(nil))
			objKey := "os-build/input/pkg-dl/" + sliceDigest[:16]
			sliceRef, cached := sliceRefs[sliceDigest]
			if !cached {
				obj, ref, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
					// Initialize the sliced directory root and attach each archive by reference.
					rootNode := unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0o755, pbTS)
					bcs.SetBlock(rootNode, true)
					dstTree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
					if err != nil {
						return err
					}
					for _, item := range matched {
						if err := attachDirentAtPath(dstTree, item.relPath, item.dirent, pbTS); err != nil {
							return err
						}
					}
					return nil
				})
				world.ReleaseObjectState(obj)
				if err != nil {
					return errors.Wrapf(err, "materialize sliced dl tree for package %q", pkgName)
				}
				sliceRef = ref.GetRootRef()
				sliceRefs[sliceDigest] = sliceRef
			}

			// Wire the per-package sliced "dl" input into GraphPlanOptions maps.
			if out.pkgInputs == nil {
				out.pkgInputs = make(map[string][]os_build.PinnedInput)
			}
			if out.pkgMat == nil {
				out.pkgMat = make(map[string]map[string]*block.BlockRef)
			}
			if out.pkgMat[pkgName] == nil {
				out.pkgMat[pkgName] = make(map[string]*block.BlockRef)
			}
			out.pkgInputs[pkgName] = append(out.pkgInputs[pkgName], os_build.PinnedInput{
				Name:      "dl",
				SourceKey: objKey,
				RootRef:   sliceRef,
				Digest:    sliceDigest,
			})
			out.pkgMat[pkgName]["dl"] = sliceRef
		}
		return nil
	})
}

// collectParentDownloadDigests reads each declared download's immutable BlockRef
// string directly from parentWS at parentDLRef so SourceDigests stay identical
// across disposable child Spaces without reading archive payload bytes.
func collectParentDownloadDigests(
	ctx context.Context,
	parentWS world.WorldState,
	parentDLRef *block.BlockRef,
	graph *os_build_showinfo.PackageGraph,
) (map[string]string, error) {
	// Skip when no parent WorldState or parent "dl" root ref is available.
	digests := make(map[string]string)
	if parentWS == nil || parentDLRef == nil || parentDLRef.GetEmpty() || graph == nil {
		return digests, nil
	}
	err := parentWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the immutable parent "dl" FSTree once and look up each declared archive.
		_, bcs := cs.BuildTransactionAtRef(nil, parentDLRef)
		dlTree, terr := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if terr != nil {
			return terr
		}
		for _, pkgName := range graph.Order {
			node := graph.Nodes[pkgName]
			if node == nil {
				continue
			}
			for _, dl := range node.Downloads {
				if _, seen := digests[dl.Source]; seen {
					continue
				}
				if _, dirent, ok := findDownloadInTree(dlTree, node, dl.Source); ok && !dirent.GetNodeRef().GetEmpty() {
					digests[dl.Source] = dirent.GetNodeRef().MarshalString()
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "collect stable parent dl archive digests")
	}
	return digests, nil
}

// attachResolvedGraphConfigInput materializes a resolved "cfg" tree carrying
// olddefconfig's normalized buildroot.config alongside all other cfg files
// (linux.fragment, linux.config, external/) and binds it to package and
// assembly scoped inputs.
func attachResolvedGraphConfigInput(
	ctx context.Context,
	childEngine world.Engine,
	resolved *ResolvedWorkspace,
	graph *os_build_showinfo.PackageGraph,
	resolvedConfig []byte,
	ts time.Time,
	out *graphScopedInputs,
) error {
	// Clone the composed cfg MapFS and replace buildroot.config with resolvedConfig.
	mfs := make(fstest.MapFS)
	for _, src := range resolved.Sources {
		if src.Name != "cfg" || src.OverrideFS == nil {
			continue
		}
		for k, v := range src.OverrideFS {
			if v == nil {
				continue
			}
			mfs[k] = &fstest.MapFile{
				Data:    slices.Clone(v.Data),
				Mode:    v.Mode,
				ModTime: v.ModTime,
			}
		}
		break
	}
	mfs["buildroot.config"] = &fstest.MapFile{
		Data: ensureTrailingNewline(string(resolvedConfig)),
		Mode: 0o644,
	}

	// Materialize the resolved cfg tree once into childEngine.
	cfgKey := "os-build/input/cfg-resolved"
	cfgRef, err := writeFSIntoChildWorld(ctx, childEngine, cfgKey, mfs, ts)
	if err != nil {
		return errors.Wrap(err, "materialize resolved graph cfg tree")
	}
	cfgDigest := digestCfgMapFS(mfs, nil)
	cfgInput := os_build.PinnedInput{
		Name:      "cfg",
		SourceKey: resolved.WorkspaceKey + "/cfg-resolved",
		RootRef:   cfgRef,
		Digest:    cfgDigest,
	}

	// Replace base "cfg" with resolved "cfg" across package steps.
	if out.skipPkgBase == nil {
		out.skipPkgBase = make(map[string]struct{})
	}
	out.skipPkgBase["cfg"] = struct{}{}
	if out.skipAssembleBase == nil {
		out.skipAssembleBase = make(map[string]struct{})
	}
	out.skipAssembleBase["cfg"] = struct{}{}
	for _, pkgName := range graph.Order {
		if out.pkgInputs == nil {
			out.pkgInputs = make(map[string][]os_build.PinnedInput)
		}
		if out.pkgMat == nil {
			out.pkgMat = make(map[string]map[string]*block.BlockRef)
		}
		if out.pkgMat[pkgName] == nil {
			out.pkgMat[pkgName] = make(map[string]*block.BlockRef)
		}
		out.pkgInputs[pkgName] = append(out.pkgInputs[pkgName], cfgInput)
		out.pkgMat[pkgName]["cfg"] = cfgRef
	}

	// Attach resolved "cfg" to assembly scoped inputs as well.
	out.assembleInputs = append(out.assembleInputs, cfgInput)
	if out.assembleMat == nil {
		out.assembleMat = make(map[string]*block.BlockRef)
	}
	out.assembleMat["cfg"] = cfgRef
	return nil
}

// findDownloadInTree locates archive source inside dlTree under node.DlDir,
// node.Name, or the root of dlTree without allowing path traversal.
func findDownloadInTree(
	dlTree *unixfs_block.FSTree,
	node *os_build_showinfo.PackageNode,
	source string,
) (string, *unixfs_block.Dirent, bool) {
	// Reject empty or traversal archive names before touching UnixFS.
	cleanSrc := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(source)), "/")
	if cleanSrc == "" || cleanSrc == "." || strings.Contains(source, "..") {
		return "", nil, false
	}

	// Probe Buildroot's standard <dl_dir>/<source>, <pkg>/<source>, and flat <source> layouts.
	candidates := make([]string, 0, 3)
	if dlDir := strings.Trim(strings.TrimSpace(node.DlDir), "/"); dlDir != "" && !strings.Contains(dlDir, "..") {
		candidates = append(candidates, path.Join(dlDir, cleanSrc))
	}
	if pkgDir := strings.Trim(strings.TrimSpace(node.Name), "/"); pkgDir != "" && pkgDir != node.DlDir && !strings.Contains(pkgDir, "..") {
		candidates = append(candidates, path.Join(pkgDir, cleanSrc))
	}
	candidates = append(candidates, cleanSrc)
	for _, rel := range candidates {
		_, dirent, err := lookupUnixFSPath(dlTree, rel)
		if err == nil && dirent != nil && dirent.GetNodeType() != unixfs_block.NodeType_NodeType_DIRECTORY {
			return rel, dirent, true
		}
	}
	return "", nil, false
}

// findDigestInTrees returns a Space-stable digest for relPath in the first
// matching UnixFS tree, or empty when absent. When hashContent is true, the
// file's raw payload bytes are SHA-256 hashed; otherwise the immutable parent
// BlockRef string is returned directly.
func findDigestInTrees(ctx context.Context, trees []*unixfs_block.FSTree, relPath string, hashContent bool) string {
	// Normalize relPath and reject traversal or absolute host paths.
	trimmed := strings.TrimPrefix(strings.TrimSpace(relPath), "./")
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, "..") {
		return ""
	}
	for _, tree := range trees {
		_, dirent, err := lookupUnixFSPath(tree, trimmed)
		if err != nil || dirent == nil || dirent.GetNodeRef().GetEmpty() {
			continue
		}
		if !hashContent {
			return dirent.GetNodeRef().MarshalString()
		}
		fileTree, ferr := tree.OpenVersion(ctx, dirent.GetNodeRef())
		if ferr != nil {
			continue
		}
		fh, herr := fileTree.BuildFileHandle(ctx)
		if herr != nil {
			continue
		}
		h := sha256.New()
		_, cerr := io.Copy(h, fh)
		_ = fh.Close()
		if cerr != nil {
			continue
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	return ""
}

// lookupUnixFSPath traverses slash-separated relative segments inside root and
// returns the terminal FSTree (for directories) and Dirent.
func lookupUnixFSPath(root *unixfs_block.FSTree, relPath string) (*unixfs_block.FSTree, *unixfs_block.Dirent, error) {
	// Split cleaned path segments and walk one directory hop per segment.
	cleaned := strings.Trim(path.Clean("/"+relPath), "/")
	if cleaned == "" || cleaned == "." {
		return root, nil, nil
	}
	parts := strings.Split(cleaned, "/")
	cur := root
	for i, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return nil, nil, errors.Errorf("invalid unixfs path %q", relPath)
		}
		if i == len(parts)-1 {
			dirent, err := cur.Lookup(seg)
			if err != nil || dirent == nil {
				return nil, nil, err
			}
			if dirent.GetNodeType() == unixfs_block.NodeType_NodeType_DIRECTORY {
				sub, subEnt, serr := cur.LookupFollowDirent(seg)
				return sub, subEnt, serr
			}
			return nil, dirent, nil
		}
		sub, subEnt, err := cur.LookupFollowDirent(seg)
		if err != nil || subEnt == nil || sub == nil {
			return nil, nil, err
		}
		if subEnt.GetNodeType() != unixfs_block.NodeType_NodeType_DIRECTORY {
			return nil, nil, nil
		}
		cur = sub
	}
	return cur, nil, nil
}

// attachDirentAtPath ensures ancestor directories exist under dst and attaches
// dirent by reference at relPath without copying file payload blocks.
func attachDirentAtPath(
	dst *unixfs_block.FSTree,
	relPath string,
	dirent *unixfs_block.Dirent,
	ts *timestamp.Timestamp,
) error {
	// Create any missing parent directories under dst along relPath.
	cleaned := strings.Trim(path.Clean("/"+relPath), "/")
	parts := strings.Split(cleaned, "/")
	cur := dst
	for _, seg := range parts[:len(parts)-1] {
		sub, subEnt, err := cur.LookupFollowDirent(seg)
		if err != nil {
			return err
		}
		if subEnt != nil && sub != nil {
			cur = sub
			continue
		}
		created, err := cur.Mkdir(0o755, ts, seg)
		if err != nil {
			return err
		}
		cur = created[seg]
	}

	// Attach the target file dirent by reference when not already attached.
	fileName := parts[len(parts)-1]
	existing, err := cur.Lookup(fileName)
	if err != nil {
		return err
	}
	if existing != nil {
		return nil
	}
	_, err = cur.Mknod(fileName, dirent.GetNodeType(), dirent.GetNodeRef().Clone(), 0, ts)
	return err
}
