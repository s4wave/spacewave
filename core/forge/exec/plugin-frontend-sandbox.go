//go:build !js && !tinygo

package space_exec

import (
	"cmp"
	"context"
	stderrors "errors"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/fsnotify"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/s4wave/spacewave/core/transport"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/protocol"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	stream_srpc_server "github.com/s4wave/spacewave/net/stream/srpc/server"
	s4wave_sandbox_devcache "github.com/s4wave/spacewave/sdk/sandbox/devcache"
)

const (
	// sandboxFrontendDialTimeout bounds how long the Worker waits for the
	// sandboxed bldr frontend-socket process to bind /run/spacewave/frontend.sock.
	sandboxFrontendDialTimeout = 45 * time.Second
	// defaultFrontendSandboxMilliCPU is the default CPU cap when a live
	// frontend PluginBuildConfig omits milli_cpu.
	defaultFrontendSandboxMilliCPU uint64 = 1000
	// defaultFrontendSandboxMemoryBytes is the default memory cap (1 GiB) when
	// a live frontend PluginBuildConfig omits memory_bytes.
	defaultFrontendSandboxMemoryBytes uint64 = 1 << 30
	// maxFrontendSandboxMilliCPU bounds the CPU request a live frontend
	// PluginBuildConfig may ask for (8 cores).
	maxFrontendSandboxMilliCPU uint64 = 8000
	// maxFrontendSandboxMemoryBytes bounds the memory request a live frontend
	// PluginBuildConfig may ask for (8 GiB).
	maxFrontendSandboxMemoryBytes uint64 = 8 << 30
)

// buildFrontendSandboxSpec builds the NETWORK_MODE_SPACE_ONLY SandboxSpec for
// one live Vite authoring session: read-only CoW /workspace, tmpfs /tmp,
// optional read-only CoW /sdk and devcache mounts, deterministic offline
// environment with zero host secrets, and PluginBuildConfig CPU/memory limits.
func (h *buildPluginHandler) buildFrontendSandboxSpec(
	hasSDK bool,
	withDevCache bool,
	cacheRepoKey string,
) (*forge_sandbox.SandboxSpec, error) {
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

	// Attach /workspace (read-only CoW), /tmp, and optional /sdk with no /out mount.
	mounts := []*forge_sandbox.Mount{
		{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_UNIXFS,
			Source:   h.source.GetKey(),
			Target:   bldr_sandbox.DefaultWorkspaceDir,
			ReadOnly: true,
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

	// Bound live frontend CPU and memory limits to defend against direct
	// Execution submissions requesting unbounded host resources.
	milliCPU := cmp.Or(h.config.GetMilliCpu(), defaultFrontendSandboxMilliCPU)
	if milliCPU > maxFrontendSandboxMilliCPU {
		return nil, errors.Errorf("live frontend milli_cpu %d exceeds limit %d", milliCPU, maxFrontendSandboxMilliCPU)
	}
	memoryBytes := cmp.Or(h.config.GetMemoryBytes(), defaultFrontendSandboxMemoryBytes)
	if memoryBytes > maxFrontendSandboxMemoryBytes {
		return nil, errors.Errorf("live frontend memory_bytes %d exceeds limit %d", memoryBytes, maxFrontendSandboxMemoryBytes)
	}

	// Assemble the SandboxSpec with NETWORK_MODE_SPACE_ONLY and capacity limits.
	spec := &forge_sandbox.SandboxSpec{
		Root:           root,
		IsolationFloor: floor,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		Entrypoint:     []string{entrypoint},
		Args: bldr_sandbox.FrontendSocketArgs(
			bldr_sandbox.DefaultWorkspaceDir,
			bldr_sandbox.DefaultSDKDir,
			bldr_sandbox.DefaultFrontendSocketPath,
			h.configPath,
			h.config.GetFrontendRoutePrefix(),
		),
		Env:                env,
		Workdir:            bldr_sandbox.DefaultWorkspaceDir,
		MilliCpu:           milliCPU,
		MemoryBytes:        memoryBytes,
		Mounts:             mounts,
		StopTimeoutSeconds: uint32(sandboxBuildStopTimeout / time.Second),
	}

	// Attach read-only CoW devcache mounts when configured on this Worker.
	if withDevCache {
		if err := s4wave_sandbox_devcache.AddPluginBuildMounts(spec, cacheRepoKey); err != nil {
			return nil, errors.Wrap(err, "attach plugin frontend devcache mounts")
		}
	}
	return spec, nil
}

// executeSandboxedFrontend runs a live plugin frontend authoring session inside
// the configured SandboxRuntime with NETWORK_MODE_SPACE_ONLY, exposing only one
// per-build Unix socket at /run/spacewave/frontend.sock. It proxies SRPCFrontend
// to the single authorized author, pushes accepted Space source diffs over the
// same socket, and tears down and reaps the sandbox as soon as Watch ends.
func (h *buildPluginHandler) executeSandboxedFrontend(ctx context.Context) error {
	// Log live frontend start and resolve the optional /sdk cursor in memory.
	if err := h.handle.WriteLog(ctx, "info", "Serving live frontend for "+h.manifestID+" from "+h.source.GetKey()+" in sandbox"); err != nil {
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
	case !h.sandbox.SDKInRoot:
		var err error
		sdkCursor, err = NewCarriedSDKCursor()
		if err != nil {
			return errors.Wrap(err, "build carried sandbox sdk cursor")
		}
		defer sdkCursor.Release()
	}

	// Build the NETWORK_MODE_SPACE_ONLY spec, select the backend, and lock s4fs-ns root RO.
	spec, err := h.buildFrontendSandboxSpec(sdkCursor != nil, useDevCache, cacheRepoKey)
	if err != nil {
		return err
	}
	rt, caps, err := h.selectSandboxRuntime(ctx, spec)
	if err != nil {
		return errors.Wrap(err, "select plugin frontend sandbox runtime")
	}
	if caps.GetBackendId() == forge_sandbox.BackendS4fsNs && spec.GetBackend() == nil {
		spec.Backend = &forge_sandbox.SandboxSpec_S4FsNs{
			S4FsNs: &forge_sandbox.S4FsNsBackendConfig{ReadOnlyRoot: true},
		}
	}

	// Resolve toolchain root cursor and host devcache directories before opening storage.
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

	// Create one private owner-only per-build socket directory and guarantee removal.
	sockDir, err := os.MkdirTemp(shortFrontendSocketTempDir(), "sw-fe-")
	if err != nil {
		return errors.Wrap(err, "create frontend sandbox socket dir")
	}
	defer func() { _ = os.RemoveAll(sockDir) }()
	if err := os.Chmod(sockDir, 0o700); err != nil {
		return errors.Wrap(err, "protect frontend sandbox socket dir")
	}
	hostSockPath := filepath.Join(sockDir, bldr_sandbox.DefaultFrontendSocketName)

	// Seed the initial source-root block-ref snapshot before starting the sandbox.
	differ := newSourceRootDiffer()
	if err := differ.Seed(ctx, h.handle, h.source.GetRootRef()); err != nil {
		return errors.Wrap(err, "seed live frontend source snapshot")
	}

	// Mount the pinned Space source cursor read-only CoW without host /tmp checkout.
	return h.handle.AccessStorage(ctx, h.source.GetRootRef(), func(cursor *bucket_lookup.Cursor) error {
		// Open the pinned Space UnixFS source tree directly from storage blocks.
		workspaceCursor := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cursor.Clone(), nil)
		defer workspaceCursor.Release()

		// Bind /workspace, optional /sdk, devcache dirs, and the private socket dir.
		mountCursors := map[string]unixfs.FSCursor{
			bldr_sandbox.DefaultWorkspaceDir: workspaceCursor,
		}
		if sdkCursor != nil {
			mountCursors[bldr_sandbox.DefaultSDKDir] = sdkCursor
		}
		runtimeID := sandboxFrontendRuntimeID(h.handle.GetExecutionUniqueId())
		startReq := &forge_sandbox.StartRequest{
			RuntimeID:         runtimeID,
			SpaceID:           h.sandbox.SpaceID,
			Spec:              spec,
			RootCursor:        rootCursor,
			MountCursors:      mountCursors,
			CacheDirs:         cacheDirs,
			StagedRoots:       []string{sockDir},
			SpaceSocketPath:   sockDir,
			SpaceSocketTarget: bldr_sandbox.DefaultFrontendSocketDir,
		}

		// Launch the sandbox and guarantee bounded Stop/reap on every exit path.
		startRes, err := rt.Start(ctx, startReq)
		if err != nil {
			return errors.Wrap(err, "start plugin frontend sandbox")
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
		defer func() { _ = stopSandbox() }()

		// Track unexpected sandbox exit separately from clean author detach.
		runCtx, stop := context.WithCancel(ctx)
		defer stop()
		var authorDetached atomic.Bool
		var sandboxExitedEarly atomic.Bool
		onAuthorDetach := func() {
			authorDetached.Store(true)
			stop()
		}

		// Monitor sandbox exit in the background so unexpected crashes cancel runCtx.
		waitCtx, cancelWait := context.WithCancel(context.WithoutCancel(ctx))
		defer cancelWait()
		type sandboxExit struct {
			code   int
			output string
			err    error
		}
		exited := make(chan sandboxExit, 1)
		go func() {
			code, output, waitErr := startRes.Wait(waitCtx)
			if !authorDetached.Load() && ctx.Err() == nil {
				sandboxExitedEarly.Store(true)
			}
			exited <- sandboxExit{code: code, output: output, err: waitErr}
			stop()
		}()
		drainExit := func() sandboxExit {
			cancelWait()
			return <-exited
		}

		// Dial the sandboxed bldr frontend-socket over the single per-build socket.
		dialCtx, cancelDial := context.WithTimeout(runCtx, sandboxFrontendDialTimeout)
		conn, dialErr := dialFrontendSocketWithRetry(dialCtx, hostSockPath)
		cancelDial()
		if dialErr != nil {
			stopErr := stopSandbox()
			exit := drainExit()
			h.logSandboxFailure(ctx, exit.output)
			if offlineErr := s4wave_sandbox_devcache.ClassifyOfflineError(exit.output, cacheRepoKey); offlineErr != nil {
				return offlineErr
			}
			if exit.code != 0 && exit.err == nil {
				return errors.Errorf("sandbox plugin frontend exited with status %d before ready", exit.code)
			}
			if stopErr != nil && ctx.Err() == nil {
				return errors.Wrapf(dialErr, "dial sandbox frontend socket (stop err: %v)", stopErr)
			}
			return errors.Wrap(dialErr, "dial sandbox frontend socket")
		}

		// Open one persistent starpc MuxedConn over the per-build Unix socket.
		mc, err := srpc.NewMuxedConnWithRwc(runCtx, conn, true, nil)
		if err != nil {
			_ = conn.Close()
			_ = stopSandbox()
			drainExit()
			return errors.Wrap(err, "open sandbox frontend mux")
		}
		closeMux := func() {
			mc.Close()
			_ = conn.Close()
		}
		defer closeMux()
		srpcClient := srpc.NewClientWithMuxedConn(mc)
		frontendClient := frontend.NewSRPCFrontendClient(srpcClient)
		syncClient := bldr_sandbox.NewSRPCSandboxFrontendSyncClient(srpcClient)

		// Serve the authenticated single-author SRPCFrontend proxy and push Space edits.
		serveErr := h.serveSandboxedFrontend(runCtx, onAuthorDetach, frontendClient, syncClient, differ)

		// Stop and reap the sandbox cleanly before returning from the execution.
		closeMux()
		stopErr := stopSandbox()
		exit := drainExit()
		if serveErr != nil {
			h.logSandboxFailure(ctx, exit.output)
			return serveErr
		}
		if stopErr != nil {
			return errors.Wrap(stopErr, "stop plugin frontend sandbox")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if sandboxExitedEarly.Load() && !authorDetached.Load() {
			h.logSandboxFailure(ctx, exit.output)
			if offlineErr := s4wave_sandbox_devcache.ClassifyOfflineError(exit.output, cacheRepoKey); offlineErr != nil {
				return offlineErr
			}
			if exit.err != nil {
				return errors.Wrap(exit.err, "sandbox plugin frontend exited unexpectedly")
			}
			return errors.Errorf("sandbox plugin frontend exited unexpectedly with status %d", exit.code)
		}
		return nil
	})
}

// serveSandboxedFrontend exposes the authenticated single-author SRPCFrontend
// route on transportBus and streams accepted Space source diffs to the sandbox
// until the authoring Watch closes or the execution context cancels.
func (h *buildPluginHandler) serveSandboxedFrontend(
	runCtx context.Context,
	stop context.CancelFunc,
	frontendClient frontend.SRPCFrontendClient,
	syncClient bldr_sandbox.SRPCSandboxFrontendSyncClient,
	differ *sourceRootDiffer,
) error {
	// Resolve the transport bus for a remote authoring Session.
	transportBus := h.bus
	if h.config.GetFrontendPeerId() != h.handle.GetPeerId().String() {
		var releaseTransport func()
		var err error
		transportBus, releaseTransport, err = transport.ResolveSessionBus(runCtx, h.bus, h.handle.GetPeerId(), stop)
		if err != nil {
			return err
		}
		defer releaseTransport()
	}

	// Register the single-author PluginFrontend wrapper over the Unix socket proxy.
	attachment := NewPluginFrontend(newSandboxFrontendProxy(frontendClient), stop)
	mux := srpc.NewMux()
	if err := frontend.SRPCRegisterFrontend(mux, attachment); err != nil {
		return err
	}

	// Cancel and close pending RPC streams immediately when runCtx ends.
	invoker := srpc.InvokerFunc(func(serviceID, methodID string, stream srpc.Stream) (bool, error) {
		// Cancel the call context and close the stream when runCtx ends.
		callCtx, cancel := context.WithCancel(stream.Context())
		stopCancel := context.AfterFunc(runCtx, func() {
			cancel()
			_ = stream.Close()
		})
		defer stopCancel()
		defer cancel()
		return mux.InvokeMethod(serviceID, methodID, srpc.NewStreamWithContext(stream, callCtx))
	})

	// Expose the frontend route on transportBus until authoring ends.
	release, err := transportBus.AddController(runCtx, h.frontendServer(transportBus, invoker), nil)
	if err != nil {
		return err
	}
	defer release()

	// Follow accepted Space source roots and push diffs over the sandbox socket.
	err = h.watchSandboxedFrontendSource(runCtx, syncClient, differ)
	if runCtx.Err() != nil {
		return nil
	}
	return err
}

// watchSandboxedFrontendSource observes accepted revisions of the Space source
// object and pushes file diffs over the single per-build Unix socket into the
// sandboxed Vite workspace without touching host disk.
func (h *buildPluginHandler) watchSandboxedFrontendSource(
	ctx context.Context,
	syncClient bldr_sandbox.SRPCSandboxFrontendSyncClient,
	differ *sourceRootDiffer,
) error {
	// Open the source World object and track its last synced root ref.
	ws := world.NewEngineWorldState(h.engine, false)
	object, err := world.MustGetObject(ctx, ws, h.source.GetKey())
	if err != nil {
		return err
	}
	defer world.ReleaseObjectState(object)
	previous := h.source.GetRootRef()
	for {
		// Wait for each accepted root and push changed files to the sandbox.
		root, revision, err := object.GetRootRef(ctx)
		if err != nil {
			return err
		}
		if !root.EqualVT(previous) {
			changes, commit, err := differ.Diff(ctx, h.handle, root)
			if err != nil {
				return err
			}
			if len(changes) > 0 {
				if _, err := syncClient.ApplySourceChanges(ctx, &bldr_sandbox.ApplySourceChangesRequest{
					Changes: changes,
				}); err != nil {
					return err
				}
			}
			commit()
			previous = root
		}
		if _, err := object.WaitRev(ctx, revision+1, false); err != nil {
			return err
		}
	}
}

// dialFrontendSocketWithRetry watches the private socket directory for
// creation events and dials hostSockPath as soon as the sandbox binds it,
// using bounded backoff only for the brief window between bind and listen.
// Symlink or non-socket errors fail immediately without retrying.
func dialFrontendSocketWithRetry(ctx context.Context, hostSockPath string) (net.Conn, error) {
	// Watch the per-build socket directory before probing so creation events are never missed.
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, errors.Wrap(err, "watch frontend sandbox socket dir")
	}
	defer func() { _ = watcher.Close() }()
	if err := watcher.Add(filepath.Dir(hostSockPath)); err != nil {
		return nil, errors.Wrap(err, "watch frontend sandbox socket dir")
	}

	// Probe immediately, then wait on fsnotify events or bounded retry on ECONNREFUSED.
	const (
		minRetry = 10 * time.Millisecond
		maxRetry = 200 * time.Millisecond
	)
	retry := minRetry
	for {
		conn, dialErr := dialSandboxFrontendSocket(ctx, hostSockPath)
		if dialErr == nil {
			return conn, nil
		}
		if !isRetryableFrontendSocketErr(dialErr) {
			return nil, dialErr
		}
		var retryC <-chan time.Time
		var timer *time.Timer
		if stderrors.Is(dialErr, syscall.ECONNREFUSED) {
			timer = time.NewTimer(retry)
			retryC = timer.C
			retry = min(retry*2, maxRetry)
		} else {
			retry = minRetry
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return nil, ctx.Err()
		case <-watcher.Events:
		case <-retryC:
		case watchErr := <-watcher.Errors:
			if watchErr != nil {
				if timer != nil {
					timer.Stop()
				}
				return nil, watchErr
			}
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// isRetryableFrontendSocketErr reports whether err indicates the sandbox has
// not yet bound or begun accepting on its Unix socket.
func isRetryableFrontendSocketErr(err error) bool {
	return stderrors.Is(err, fs.ErrNotExist) ||
		stderrors.Is(err, syscall.ENOENT) ||
		stderrors.Is(err, syscall.ECONNREFUSED)
}

// sandboxFrontendRuntimeID derives a deterministic, filesystem-safe runtime ID
// for one live plugin frontend sandbox execution.
func sandboxFrontendRuntimeID(execID string) string {
	cleaned := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_").Replace(strings.TrimSpace(execID))
	if cleaned == "" {
		return "plugin-frontend"
	}
	return "plugin-frontend-" + cleaned
}

// shortFrontendSocketTempDir selects a short parent directory so Unix domain
// socket paths stay well within Linux and macOS sun_path length limits.
func shortFrontendSocketTempDir() string {
	if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
		return "/tmp"
	}
	return os.TempDir()
}

// frontendServer routes a local Session directly and authenticates remote callers.
func (h *buildPluginHandler) frontendServer(transportBus bus.Bus, invoker srpc.Invoker) controller.Controller {
	// Local callers already hold the mounted Session's Resource capability.
	info := controller.NewInfo("space/plugin-frontend", controller.MustParseVersion("0.0.1"), "Space plugin frontend attachment")
	protocolID := PluginFrontendProtocol(h.config.GetFrontendId())
	if h.config.GetFrontendPeerId() == h.handle.GetPeerId().String() {
		return bifrost_rpc.NewRpcServiceController(info, bifrost_rpc.NewRpcServiceBuilder(invoker),
			[]string{string(protocolID) + "/"}, true, nil, nil, nil)
	}

	// A remote stream must belong to the exact author named in the queued grant.
	authenticated := srpc.NewMux(srpc.InvokerFunc(func(serviceID, methodID string, stream srpc.Stream) (bool, error) {
		mounted, err := link.MustGetMountedStreamContext(stream.Context())
		if err != nil {
			return true, err
		}
		if mounted.GetPeerID().String() != h.config.GetFrontendPeerId() {
			return true, errors.New("frontend attachment belongs to another Session")
		}
		return invoker.InvokeMethod(serviceID, methodID, stream)
	}))
	return stream_srpc_server.NewServerWithMux(transportBus, h.le, info,
		authenticated, []protocol.ID{protocolID}, []string{h.handle.GetPeerId().String()}, false)
}
