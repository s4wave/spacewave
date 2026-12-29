//go:build !js && !tinygo

package space_exec

import (
	"context"
	stderrors "errors"
	"maps"
	"path"
	"strings"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/pkg/errors"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	s4wave_sandbox_devcache "github.com/s4wave/spacewave/sdk/sandbox/devcache"
	"github.com/sirupsen/logrus"
)

const (
	// sandboxBuildStopTimeout bounds sandbox teardown after exit or failure.
	sandboxBuildStopTimeout = 15 * time.Second
	// sandboxBuildErrorLogLimit caps diagnostic output logged on sandbox exit failure.
	sandboxBuildErrorLogLimit = 4096
)

// SandboxBuildConfig configures sandboxed execution for immutable non-block
// plugin builds. When configured on a plugin build handler, every non-block
// immutable build executes inside the selected SandboxRuntime with
// NETWORK_MODE_NONE, read-only CoW /workspace, read-only CoW devcache mounts
// when configured, and an ephemeral /out cursor, never falling back to host
// execution.
type SandboxBuildConfig struct {
	// Runtime executes the sandbox build directly when set.
	Runtime forge_sandbox.SandboxRuntime
	// Registry selects a compatible sandbox backend when Runtime is nil.
	Registry *forge_sandbox.Registry
	// Consent checks local DevicePolicy when selecting from Registry.
	Consent forge_sandbox.PolicyConsent
	// SpaceID identifies the requesting Space for StartRequest and Consent.
	SpaceID string
	// Root declares the SandboxRoot descriptor for the toolchain rootfs.
	// Defaults to UnixfsRoot{ObjectKey: "toolchain/bldr"}.
	Root *forge_sandbox.SandboxRoot
	// MountResolver resolves the toolchain root (including signed os/release
	// images) and MOUNT_KIND_CACHE host directories for each build when
	// ResolveRoot or ResolveCacheDirs are not overridden.
	MountResolver forge_sandbox.MountResolver
	// ResolveRoot opens the read-only toolchain RootCursor for one build.
	// The handler releases the returned cursor after stopping the sandbox.
	ResolveRoot func(ctx context.Context) (unixfs.FSCursor, error)
	// ResolveSDK optionally opens a read-only UnixFS cursor mounted at /sdk.
	// When nil and SDKInRoot is false, JS plugin builds automatically mount
	// an in-memory carried TypeScript SDK cursor without writing to host disk.
	// The handler releases the returned cursor after stopping the sandbox.
	ResolveSDK func(ctx context.Context) (unixfs.FSCursor, error)
	// ResolveCacheDirs optionally resolves MOUNT_KIND_CACHE target paths to
	// host directories when MountResolver is nil or overridden.
	ResolveCacheDirs func(ctx context.Context, spec *forge_sandbox.SandboxSpec) (map[string]string, error)
	// CacheRepoKey optionally sets the Space object key scoping devcache
	// volumes. Defaults to the pinned plugin source object key.
	CacheRepoKey string
	// SDKInRoot indicates that the toolchain root already packages /sdk so the
	// handler should not attach a separate carried SDK cursor mount.
	SDKInRoot bool
	// BldrEntrypoint overrides the bldr binary path inside the sandbox.
	// Defaults to /usr/bin/bldr.
	BldrEntrypoint string
	// Env adds explicit operator-controlled environment variables inside the
	// sandbox. Host process environment variables are never inherited.
	Env map[string]string
	// IsolationFloor sets the minimum required isolation floor.
	// Defaults to ISOLATION_FLOOR_LINUX_NAMESPACE.
	IsolationFloor forge_sandbox.IsolationFloor
	// Limits bounds the untrusted /out bundle accepted by trusted Worker ingestion.
	Limits bldr_sandbox.BundleLimits
}

// NewDefaultRegistryWithSandbox creates the default space exec handler registry
// with non-block immutable plugin builds routed through sandbox.
func NewDefaultRegistryWithSandbox(b bus.Bus, sandbox *SandboxBuildConfig) *Registry {
	r := NewDefaultRegistryWithBus(b)
	r.Register(BuildPluginConfigID, NewBuildPluginHandlerWithSandbox(b, sandbox))
	return r
}

// NewBuildPluginHandlerWithSandbox returns a plugin build handler factory that
// runs immutable non-block builds inside the configured sandbox runtime.
func NewBuildPluginHandlerWithSandbox(b bus.Bus, sandbox *SandboxBuildConfig) HandlerFactory {
	return func(
		ctx context.Context,
		le *logrus.Entry,
		ws world.WorldState,
		handle forge_target.ExecControllerHandle,
		inputs forge_target.InputMap,
		data []byte,
	) (Handler, error) {
		handler, err := NewBuildPluginHandlerWithRepositoryCompiler(ctx, b, le, ws, handle, inputs, data, newRepositoryCompiler)
		if err != nil {
			return nil, err
		}
		if bp, ok := handler.(*buildPluginHandler); ok {
			bp.sandbox = sandbox
		}
		return handler, nil
	}
}

// buildSandboxSpec builds the isolated forge_sandbox.SandboxSpec for one
// immutable plugin build: read-only CoW /workspace, writable ephemeral /out,
// tmpfs /tmp, optional read-only CoW /sdk, optional read-only CoW devcache
// mounts, NETWORK_MODE_NONE, deterministic offline environment with zero host
// secrets, and PluginBuildConfig CPU/memory limits.
func (h *buildPluginHandler) buildSandboxSpec(hasSDK, withDevCache bool, cacheRepoKey string) (*forge_sandbox.SandboxSpec, error) {
	// Resolve isolation floor, toolchain root descriptor, and bldr entrypoint.
	floor := h.sandbox.IsolationFloor
	if floor == forge_sandbox.IsolationFloor_ISOLATION_FLOOR_UNKNOWN {
		floor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE
	}
	root := h.sandbox.Root.CloneVT()
	if root == nil {
		root = &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Unixfs{
				Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: "toolchain/bldr"},
			},
		}
	}
	entrypoint := strings.TrimSpace(h.sandbox.BldrEntrypoint)
	if entrypoint == "" {
		entrypoint = bldr_sandbox.DefaultBldrEntrypoint
	}

	// Build a minimal deterministic offline environment without inheriting host env.
	env := map[string]string{
		"HOME":         "/tmp",
		"TMPDIR":       "/tmp",
		"PATH":         "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"GOPROXY":      "off",
		"GOSUMDB":      "off",
		"BLDR_OFFLINE": "1",
	}
	maps.Copy(env, h.sandbox.Env)

	// Attach /workspace (read-only CoW), /out (writable ephemeral), /tmp, and optional /sdk.
	mounts := []*forge_sandbox.Mount{
		{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_UNIXFS,
			Source:   h.source.GetKey(),
			Target:   bldr_sandbox.DefaultWorkspaceDir,
			ReadOnly: true,
		},
		{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_UNIXFS,
			Source:   "sandbox/out",
			Target:   bldr_sandbox.DefaultOutDir,
			ReadOnly: false,
		},
		{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_TMPFS,
			Target:   "/tmp",
			ReadOnly: false,
		},
	}
	if hasSDK {
		mounts = append(mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_UNIXFS,
			Source:   "toolchain/sdk",
			Target:   bldr_sandbox.DefaultSDKDir,
			ReadOnly: true,
		})
	}

	// Assemble the SandboxSpec with NETWORK_MODE_NONE and requested capacity limits.
	spec := &forge_sandbox.SandboxSpec{
		Root:           root,
		IsolationFloor: floor,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{entrypoint},
		Args: bldr_sandbox.BuildSandboxArgs(
			bldr_sandbox.DefaultWorkspaceDir,
			bldr_sandbox.DefaultSDKDir,
			bldr_sandbox.DefaultOutDir,
			h.configPath,
			h.manifestID,
			h.platformID,
			string(manifest.BuildType_DEV),
		),
		Env:                env,
		Workdir:            bldr_sandbox.DefaultWorkspaceDir,
		MilliCpu:           h.config.GetMilliCpu(),
		MemoryBytes:        h.config.GetMemoryBytes(),
		Mounts:             mounts,
		StopTimeoutSeconds: uint32(sandboxBuildStopTimeout / time.Second),
	}

	// Attach read-only CoW devcache mounts and tool cache environment variables
	// when a cache directory resolver is wired on this Worker.
	if withDevCache {
		if err := s4wave_sandbox_devcache.AddPluginBuildMounts(spec, cacheRepoKey); err != nil {
			return nil, errors.Wrap(err, "attach plugin build devcache mounts")
		}
	}
	return spec, nil
}

// selectSandboxRuntime resolves the configured sandbox backend and enforces
// capability checks without downgrading isolation. Missing or host-unavailable
// runtimes join ErrSandboxRuntimeRequired so callers can match either error.
func (h *buildPluginHandler) selectSandboxRuntime(
	ctx context.Context,
	spec *forge_sandbox.SandboxSpec,
) (forge_sandbox.SandboxRuntime, *forge_sandbox.BackendCapabilities, error) {
	// Validate a directly injected runtime against spec capabilities and host readiness.
	if h.sandbox.Runtime != nil {
		caps, err := h.sandbox.Runtime.Capabilities(ctx)
		if err != nil {
			return nil, nil, errors.Wrap(err, "probe plugin build sandbox runtime")
		}
		if err := forge_sandbox.ValidateBackendCapabilities(spec, caps); err != nil {
			return nil, nil, wrapSandboxCapabilityError(err)
		}
		if hc, ok := h.sandbox.Runtime.(forge_sandbox.HostChecker); ok {
			if err := hc.CheckHost(ctx, spec); err != nil {
				return nil, nil, wrapSandboxCapabilityError(err)
			}
		}
		return h.sandbox.Runtime, caps, nil
	}

	// Otherwise select from the Worker's sandbox registry with fail-closed policy.
	if h.sandbox.Registry == nil {
		return nil, nil, stderrors.Join(
			ErrSandboxRuntimeRequired,
			errors.Wrap(forge_sandbox.ErrBackendUnavailable, "plugin build sandbox runtime not configured"),
		)
	}
	rt, caps, err := h.sandbox.Registry.Select(ctx, spec, h.sandbox.Consent, h.sandbox.SpaceID)
	if err != nil {
		return nil, nil, wrapSandboxCapabilityError(err)
	}
	return rt, caps, nil
}

// wrapSandboxCapabilityError joins ErrSandboxRuntimeRequired when err reports
// an absent or host-unavailable sandbox backend, preserving policy errors.
func wrapSandboxCapabilityError(err error) error {
	if errors.Is(err, forge_sandbox.ErrBackendUnavailable) || errors.Is(err, forge_sandbox.ErrIsolationFloorUnmet) {
		return stderrors.Join(ErrSandboxRuntimeRequired, err)
	}
	return err
}

// executeSandboxed runs an immutable plugin build inside the configured
// SandboxRuntime, stops the sandbox before reading /out, validates the
// untrusted output bundle, and commits the manifest through the Worker's
// trusted World capability.
func (h *buildPluginHandler) executeSandboxed(ctx context.Context) error {
	// Log sandbox build start and resolve the optional /sdk cursor without
	// writing SDK files to host disk.
	if err := h.handle.WriteLog(ctx, "info", "Building "+h.manifestID+" from "+h.source.GetKey()+" in sandbox"); err != nil {
		return err
	}
	cacheRepoKey := strings.TrimSpace(h.sandbox.CacheRepoKey)
	if cacheRepoKey == "" {
		cacheRepoKey = h.source.GetKey()
	}
	useDevCache := h.sandbox.MountResolver != nil || h.sandbox.ResolveCacheDirs != nil
	var sdkCursor unixfs.FSCursor
	switch {
	case h.sandbox.ResolveSDK != nil:
		var err error
		sdkCursor, err = h.sandbox.ResolveSDK(ctx)
		if err != nil {
			return errors.Wrap(err, "resolve sandbox sdk cursor")
		}
		defer sdkCursor.Release()
	case !h.sandbox.SDKInRoot && h.platformID == bldr_platform.PlatformID_JS:
		var err error
		sdkCursor, err = NewCarriedSDKCursor()
		if err != nil {
			return errors.Wrap(err, "build carried sandbox sdk cursor")
		}
		defer sdkCursor.Release()
	}

	// Build the SandboxSpec, select the backend, and lock s4fs-ns to a read-only root.
	spec, err := h.buildSandboxSpec(sdkCursor != nil, useDevCache, cacheRepoKey)
	if err != nil {
		return err
	}
	rt, caps, err := h.selectSandboxRuntime(ctx, spec)
	if err != nil {
		return errors.Wrap(err, "select plugin build sandbox runtime")
	}
	if caps.GetBackendId() == forge_sandbox.BackendS4fsNs && spec.GetBackend() == nil {
		spec.Backend = &forge_sandbox.SandboxSpec_S4FsNs{
			S4FsNs: &forge_sandbox.S4FsNsBackendConfig{ReadOnlyRoot: true},
		}
	}

	// Resolve the toolchain root cursor (including signed os/release images)
	// and MOUNT_KIND_CACHE host directories before opening storage.
	var rootCursor unixfs.FSCursor
	var cacheDirs map[string]string
	if h.sandbox.MountResolver != nil {
		resolveSpec := filterSpecForMountResolver(spec, h.sandbox.ResolveRoot == nil)
		resolved, resolveErr := h.sandbox.MountResolver.ResolveMounts(ctx, resolveSpec)
		if resolveErr != nil {
			return errors.Wrap(resolveErr, "resolve sandbox toolchain root and devcache")
		}
		defer resolved.Release()
		if h.sandbox.ResolveRoot == nil {
			rootCursor = resolved.Root
		}
		cacheDirs = resolved.CacheDirs
	}
	if h.sandbox.ResolveRoot != nil {
		rootCursor, err = h.sandbox.ResolveRoot(ctx)
		if err != nil {
			return errors.Wrap(err, "resolve sandbox toolchain root")
		}
		defer rootCursor.Release()
	}
	if h.sandbox.ResolveCacheDirs != nil {
		cacheDirs, err = h.sandbox.ResolveCacheDirs(ctx, spec)
		if err != nil {
			return errors.Wrap(err, "resolve sandbox devcache directories")
		}
	}

	// Allocate an ephemeral in-memory /out cursor owned strictly by the Worker.
	outCursor := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
	defer outCursor.Release()

	// Mount the pinned Space source cursor read-only CoW without copying to host /tmp.
	err = h.handle.AccessStorage(ctx, h.source.GetRootRef(), func(cursor *bucket_lookup.Cursor) error {
		// Open the pinned Space UnixFS source tree directly from storage blocks.
		workspaceCursor := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cursor.Clone(), nil)
		defer workspaceCursor.Release()

		// Bind /workspace, /out, optional /sdk cursors, and resolved devcache dirs.
		mountCursors := map[string]unixfs.FSCursor{
			bldr_sandbox.DefaultWorkspaceDir: workspaceCursor,
			bldr_sandbox.DefaultOutDir:       outCursor,
		}
		if sdkCursor != nil {
			mountCursors[bldr_sandbox.DefaultSDKDir] = sdkCursor
		}
		runtimeID := sandboxBuildRuntimeID(h.handle.GetExecutionUniqueId())
		startReq := &forge_sandbox.StartRequest{
			RuntimeID:    runtimeID,
			SpaceID:      h.sandbox.SpaceID,
			Spec:         spec,
			RootCursor:   rootCursor,
			MountCursors: mountCursors,
			CacheDirs:    cacheDirs,
		}

		// Start the sandbox and guarantee Stop runs on every exit path.
		startRes, err := rt.Start(ctx, startReq)
		if err != nil {
			return errors.Wrap(err, "start plugin build sandbox")
		}
		stopped := false
		stopSandbox := func() error {
			// Stop the sandbox instance once with a bounded cleanup timeout.
			if stopped {
				return nil
			}
			stopped = true
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandboxBuildStopTimeout)
			defer cancel()
			_, stopErr := rt.Stop(stopCtx, runtimeID)
			return stopErr
		}
		defer func() {
			_ = stopSandbox()
		}()

		// Wait for build completion and stop the sandbox before reading /out
		// so untrusted code cannot race Worker ingestion.
		exitCode, output, waitErr := startRes.Wait(ctx)
		stopErr := stopSandbox()
		if waitErr != nil {
			h.logSandboxFailure(ctx, output)
			return errors.Wrap(waitErr, "wait plugin build sandbox")
		}
		if exitCode != 0 {
			h.logSandboxFailure(ctx, output)
			if offlineErr := s4wave_sandbox_devcache.ClassifyOfflineError(output, cacheRepoKey); offlineErr != nil {
				return offlineErr
			}
			return errors.Errorf("sandbox plugin build exited with status %d", exitCode)
		}
		if stopErr != nil {
			return errors.Wrap(stopErr, "stop plugin build sandbox")
		}
		return nil
	})
	if err != nil {
		return err
	}

	// Validate /out as untrusted input and commit through the Worker's World engine.
	return h.ingestSandboxOutput(ctx, outCursor)
}

// filterSpecForMountResolver builds a stripped SandboxSpec containing only the
// toolchain Root (when includeRoot is true) and MOUNT_KIND_CACHE mounts so a
// Space MountResolver resolves signed releases and host cache directories
// without trying to look up ephemeral /out, /sdk, or pinned /workspace mounts.
func filterSpecForMountResolver(spec *forge_sandbox.SandboxSpec, includeRoot bool) *forge_sandbox.SandboxSpec {
	// Keep only the cache mounts and optional root descriptor.
	out := &forge_sandbox.SandboxSpec{}
	if includeRoot {
		out.Root = spec.GetRoot().CloneVT()
	}
	for _, m := range spec.GetMounts() {
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_CACHE {
			out.Mounts = append(out.Mounts, m.CloneVT())
		}
	}
	return out
}

// ingestSandboxOutput validates the untrusted /out cursor, forwards bounded
// logs, commits the validated manifest to h.engine, and invokes completeBuild.
func (h *buildPluginHandler) ingestSandboxOutput(ctx context.Context, outCursor unixfs.FSCursor) error {
	// Strictly validate paths, symlinks, limits, manifest ID, platform ID, and digest.
	validated, err := bldr_sandbox.ReadAndValidateBundle(
		ctx,
		outCursor,
		h.manifestID,
		h.platformID,
		string(manifest.BuildType_DEV),
		h.sandbox.Limits,
	)
	if err != nil {
		return errors.Wrap(err, "validate sandbox build output")
	}

	// Forward validated build log entries into the Forge execution log.
	for _, entry := range validated.Logs {
		if err := h.handle.WriteLog(ctx, entry.GetLevel(), entry.GetMessage()); err != nil {
			return err
		}
	}

	// Ensure the project's builds manifest store exists in the trusted World.
	buildKey := path.Join(h.source.GetKey(), "builds")
	if _, err := manifest_world.CreateManifestStoreInEngine(ctx, h.engine, buildKey); err != nil {
		return errors.Wrap(err, "ensure plugin build manifest store")
	}

	// Write the validated dist and assets UnixFS blocks under a held stage.
	stage, err := h.engine.StageWorldState(ctx)
	if err != nil {
		return errors.Wrap(err, "stage sandbox manifest commit")
	}
	defer stage.Release()
	ts := builder.ManifestCommitTimestamp(ctx)
	manifestRef, err := world.AccessObject(ctx, stage.AccessWorldState, nil, func(bcs *block.Cursor) error {
		return manifest.CreateManifestWithBilly(ctx, bcs, validated.Manifest, validated.DistFS, validated.AssetsFS, ts)
	})
	if err != nil {
		return errors.Wrap(err, "write validated sandbox manifest blocks")
	}

	// Store and link the immutable manifest object through the trusted World engine.
	objectKey := manifest.NewManifestArtifactKey(manifestRef)
	ref := manifest.NewManifestRef(validated.Manifest.GetMeta(), manifestRef)
	ws := world.NewEngineWorldState(h.engine, true)
	if _, _, err := ws.ApplyWorldOp(
		ctx,
		manifest_world.NewStoreManifestOp(objectKey, []string{buildKey}, ref),
		h.handle.GetPeerId(),
	); err != nil {
		return errors.Wrap(err, "store validated sandbox manifest")
	}

	// Retain exact pinned source provenance, install if requested, and publish outputs.
	result := builder.NewBuilderResult(validated.Manifest, manifestRef, validated.InputManifest)
	return h.completeBuild(ctx, objectKey, ref, result)
}

// logSandboxFailure records a bounded slice of sandbox diagnostic output when
// the sandbox process exits with an error.
func (h *buildPluginHandler) logSandboxFailure(ctx context.Context, output string) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return
	}
	if len(trimmed) > sandboxBuildErrorLogLimit {
		trimmed = trimmed[len(trimmed)-sandboxBuildErrorLogLimit:]
	}
	_ = h.handle.WriteLog(ctx, "error", trimmed)
}

// sandboxBuildRuntimeID derives a deterministic, filesystem-safe runtime ID
// for one plugin build execution.
func sandboxBuildRuntimeID(execID string) string {
	cleaned := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_").Replace(strings.TrimSpace(execID))
	if cleaned == "" {
		return "plugin-build"
	}
	return "plugin-build-" + cleaned
}
