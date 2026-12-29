//go:build !js && !tinygo

package space_exec

import (
	"bytes"
	"context"
	stderrors "errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	os_container "github.com/s4wave/spacewave/os/container"
)

// namespaceBuildRuntime is a test SandboxRuntime that validates every
// StartRequest through sandbox_s4fsns.BuildContainerSpec and executes the
// workload inside a real Linux kernel namespace via bwrap (--unshare-net,
// --unshare-pid, --unshare-uts, --unshare-ipc, --clearenv, read-only root)
// without requiring /dev/s4fs on the test host.
type namespaceBuildRuntime struct {
	// bldrBinDir is the host directory containing the compiled bldr executable,
	// bound read-only at /opt/bldr.
	bldrBinDir string
	// sdkDir is an optional host directory bound read-only at /sdk.
	sdkDir string
	// extraROBindings maps container target paths to read-only host paths
	// (for example GOROOT, bun, and GOMODCACHE).
	extraROBindings map[string]string

	// mtx guards lastContainerSpec, lastStartReq, instances, startCount, and stopCount.
	mtx sync.Mutex
	// lastContainerSpec records the ContainerSpec built by s4fsns.BuildContainerSpec.
	lastContainerSpec *os_container.ContainerSpec
	// lastStartReq records the most recent StartRequest received.
	lastStartReq *forge_sandbox.StartRequest
	// instances maps active runtime IDs to their per-run state.
	instances map[string]*namespaceBuildInstance
	// startCount counts Start invocations.
	startCount int
	// stopCount counts Stop invocations.
	stopCount int
}

// namespaceBuildInstance holds one running bwrap sandbox process and its
// ephemeral workspace and output staging directories.
type namespaceBuildInstance struct {
	// cancel terminates the running bwrap command.
	cancel context.CancelFunc
	// stageDir is the ephemeral host directory holding mountpoints and /out.
	stageDir string
	// done closes once the bwrap process exits and /out is copied to outCursor.
	done chan struct{}
	// mtx guards exitCode, output, and runErr.
	mtx sync.Mutex
	// exitCode is the process exit status.
	exitCode int
	// output holds combined stdout and stderr.
	output string
	// runErr holds any non-exit error.
	runErr error
}

// newNamespaceBuildRuntime constructs a real bwrap-isolated test runtime that
// validates specs against s4fsns.BuildContainerSpec.
func newNamespaceBuildRuntime(bldrBin, sdkDir string, extraROBindings map[string]string) *namespaceBuildRuntime {
	bldrBinDir := ""
	if bldrBin != "" {
		bldrBinDir = filepath.Dir(bldrBin)
	}
	return &namespaceBuildRuntime{
		bldrBinDir:      bldrBinDir,
		sdkDir:          sdkDir,
		extraROBindings: maps.Clone(extraROBindings),
		instances:       make(map[string]*namespaceBuildInstance),
	}
}

// Capabilities advertises s4fs-ns Linux namespace capabilities so the handler
// exercises its exact s4fs-ns spec path (including ReadOnlyRoot: true).
func (r *namespaceBuildRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      forge_sandbox.BackendS4fsNs,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		},
		AbiVersion:          "s4fs-ns-test-v1",
		SupportsCacheMounts: true,
	}, nil
}

// Start validates req through sandbox_s4fsns.BuildContainerSpec, materializes
// /workspace into an ephemeral discarded CoW directory, runs the workload under
// kernel-isolated bwrap namespaces, and copies /out back into req.MountCursors["/out"].
func (r *namespaceBuildRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Validate the request through the real s4fs-ns BuildContainerSpec path.
	if runtime.GOOS != "linux" {
		return nil, errors.Wrap(forge_sandbox.ErrBackendUnavailable, "bwrap test runtime requires Linux")
	}
	cspec, err := sandbox_s4fsns.BuildContainerSpec(req, nil)
	if err != nil {
		return nil, err
	}
	wsCursor := req.MountCursors["/workspace"]
	outCursor := req.MountCursors["/out"]
	if wsCursor == nil {
		return nil, errors.New("test runtime requires /workspace cursor")
	}

	// Prepare an isolated read-only root template with pre-created mountpoints
	// plus ephemeral CoW workspace, /out, and scratch directories.
	stageDir, err := os.MkdirTemp("", "spacewave-ns-test-")
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(cspec.Mounts, func(m os_container.MountSpec) bool { return m.CopyOnWrite && m.Cursor == nil }) {
		cspec.ScratchDir = filepath.Join(stageDir, "scratch")
		if err := os.MkdirAll(cspec.ScratchDir, 0o700); err != nil {
			_ = os.RemoveAll(stageDir)
			return nil, err
		}
	}
	if err := cspec.Validate(); err != nil {
		_ = os.RemoveAll(stageDir)
		return nil, err
	}
	rootTemplate := filepath.Join(stageDir, "root")
	wsDir := filepath.Join(stageDir, "workspace")
	outDir := filepath.Join(stageDir, "out")
	cacheOverlayMounts := make(map[string]string)
	directBindMounts := make(map[string]os_container.MountSpec)
	for _, m := range cspec.Mounts {
		if m.CopyOnWrite && m.Cursor == nil && m.Source != "" {
			cacheOverlayMounts[m.Target] = m.Source
		} else if !m.CopyOnWrite && !m.Tmpfs && m.Cursor == nil && m.Source != "" {
			directBindMounts[m.Target] = m
		}
	}
	if err := prepareReadOnlyRootTemplate(rootTemplate, wsDir, outDir, r.extraROBindings, cacheOverlayMounts, directBindMounts); err != nil {
		_ = os.RemoveAll(stageDir)
		return nil, err
	}

	// Copy the pinned Space source cursor into the ephemeral CoW workspace.
	// Any writes inside /workspace vanish when stageDir is removed on Stop.
	wsHandle, err := unixfs.NewFSHandle(wsCursor)
	if err != nil {
		_ = os.RemoveAll(stageDir)
		return nil, err
	}
	syncErr := unixfs_sync.Sync(ctx, wsDir, wsHandle, unixfs_sync.DeleteMode_DeleteMode_NONE, nil)
	wsHandle.Release()
	if syncErr != nil {
		_ = os.RemoveAll(stageDir)
		return nil, errors.Wrap(syncErr, "sync workspace cursor")
	}

	// Sync an in-memory /sdk cursor into an ephemeral CoW directory when no
	// pre-built host sdkDir was configured on the test runtime.
	effectiveSDKDir := r.sdkDir
	sdkIsOverlay := false
	if effectiveSDKDir == "" && req.MountCursors["/sdk"] != nil {
		sdkStage := filepath.Join(stageDir, "sdk")
		if err := os.MkdirAll(sdkStage, 0o755); err != nil {
			_ = os.RemoveAll(stageDir)
			return nil, err
		}
		sdkHandle, err := unixfs.NewFSHandle(req.MountCursors["/sdk"])
		if err != nil {
			_ = os.RemoveAll(stageDir)
			return nil, err
		}
		sdkSyncErr := unixfs_sync.Sync(ctx, sdkStage, sdkHandle, unixfs_sync.DeleteMode_DeleteMode_NONE, nil)
		sdkHandle.Release()
		if sdkSyncErr != nil {
			_ = os.RemoveAll(stageDir)
			return nil, errors.Wrap(sdkSyncErr, "sync sdk cursor")
		}
		effectiveSDKDir = sdkStage
		sdkIsOverlay = true
	}

	// Build bwrap arguments enforcing kernel network, PID, UTS, IPC isolation,
	// read-only root, CoW devcache overlays, clean environment, and zero host
	// $HOME or /tmp visibility.
	bwrapOutDir := ""
	if outCursor != nil {
		bwrapOutDir = outDir
	}
	bwrapArgs := buildTestBwrapArgs(rootTemplate, wsDir, bwrapOutDir, r.bldrBinDir, effectiveSDKDir, sdkIsOverlay, r.extraROBindings, cacheOverlayMounts, directBindMounts, req.Spec)
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	inst := &namespaceBuildInstance{
		cancel:   cancel,
		stageDir: stageDir,
		done:     make(chan struct{}),
	}
	r.mtx.Lock()
	r.lastContainerSpec = cspec
	r.lastStartReq = req
	r.instances[req.RuntimeID] = inst
	r.startCount++
	r.mtx.Unlock()

	// Run bwrap asynchronously and sync /out back into outCursor upon exit.
	go func() {
		defer close(inst.done)
		defer cancel()
		cmd := exec.CommandContext(runCtx, "bwrap", bwrapArgs...)
		var combined bytes.Buffer
		cmd.Stdout = &combined
		cmd.Stderr = &combined
		err := cmd.Run()
		exitCode := 0
		var runErr error
		if err != nil {
			exitCode = -1
			runErr = err
			if exitErr, ok := stderrors.AsType[*exec.ExitError](err); ok {
				exitCode = exitErr.ExitCode()
				runErr = nil
			}
		}
		if outCursor != nil {
			if copyErr := copyHostDirToCursor(runCtx, outDir, outCursor); copyErr != nil && runErr == nil {
				runErr = copyErr
			}
		}
		inst.mtx.Lock()
		inst.exitCode = exitCode
		inst.output = combined.String()
		inst.runErr = runErr
		inst.mtx.Unlock()
	}()

	// Return the runtime identity and completion waiter.
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendS4fsNs,
			Id:      req.RuntimeID,
		},
		Wait: func(waitCtx context.Context) (int, string, error) {
			select {
			case <-inst.done:
				inst.mtx.Lock()
				defer inst.mtx.Unlock()
				return inst.exitCode, inst.output, inst.runErr
			case <-waitCtx.Done():
				return -1, "", waitCtx.Err()
			}
		},
	}, nil
}

// Stop terminates the bwrap instance and deletes its ephemeral staging folder.
func (r *namespaceBuildRuntime) Stop(ctx context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Detach the instance record and increment stopCount under the mutex.
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	delete(r.instances, runtimeID)
	r.stopCount++
	r.mtx.Unlock()
	if !ok {
		return nil, forge_sandbox.ErrRuntimeNotFound
	}

	// Cancel the process, await exit, and discard ephemeral workspace files.
	inst.cancel()
	select {
	case <-inst.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	_ = os.RemoveAll(inst.stageDir)
	return &forge_runtime.CleanupReceipt{
		RuntimeIdentity: runtimeID,
		RuntimeStopped:  true,
		Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
	}, nil
}

// Snapshot is unsupported by the test runtime.
func (r *namespaceBuildRuntime) Snapshot(context.Context, string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unsupported by the test runtime.
func (r *namespaceBuildRuntime) Restore(context.Context, *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Attach is unsupported by the test runtime.
func (r *namespaceBuildRuntime) Attach(context.Context, string, *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports whether runtimeID is still active.
func (r *namespaceBuildRuntime) Reconcile(_ context.Context, identity *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	r.mtx.Lock()
	_, running := r.instances[identity.GetId()]
	r.mtx.Unlock()
	return &forge_sandbox.ReconcileResult{Running: running}, nil
}

// counts returns the observed Start and Stop counts.
func (r *namespaceBuildRuntime) counts() (int, int) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.startCount, r.stopCount
}

// containerSpec returns the last ContainerSpec built by s4fsns.BuildContainerSpec.
func (r *namespaceBuildRuntime) containerSpec() *os_container.ContainerSpec {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.lastContainerSpec
}

// prepareReadOnlyRootTemplate pre-creates every directory and file mountpoint
// inside rootTemplate before bwrap binds it read-only at /.
func prepareReadOnlyRootTemplate(rootTemplate, wsDir, outDir string, extraROBindings, cacheOverlayMounts map[string]string, directBindMounts map[string]os_container.MountSpec) error {
	// Create base mountpoint directories and ephemeral staging directories.
	dirs := []string{
		rootTemplate, wsDir, outDir,
		filepath.Join(rootTemplate, "usr"),
		filepath.Join(rootTemplate, "bin"),
		filepath.Join(rootTemplate, "sbin"),
		filepath.Join(rootTemplate, "lib"),
		filepath.Join(rootTemplate, "lib64"),
		filepath.Join(rootTemplate, "etc"),
		filepath.Join(rootTemplate, "etc", "alternatives"),
		filepath.Join(rootTemplate, "etc", "ssl"),
		filepath.Join(rootTemplate, "opt", "bldr"),
		filepath.Join(rootTemplate, "dev"),
		filepath.Join(rootTemplate, "proc"),
		filepath.Join(rootTemplate, "tmp"),
		filepath.Join(rootTemplate, "workspace"),
		filepath.Join(rootTemplate, "run"),
		filepath.Join(rootTemplate, "run", "spacewave"),
		filepath.Join(rootTemplate, "sdk"),
		filepath.Join(rootTemplate, "out"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}

	// Pre-create file mountpoints, loopback /etc/hosts, and extra mountpoints.
	if err := os.WriteFile(filepath.Join(rootTemplate, "etc", "ld.so.cache"), nil, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rootTemplate, "etc", "hosts"), []byte("127.0.0.1 localhost\n::1 localhost\n"), 0o644); err != nil {
		return err
	}
	for target, m := range directBindMounts {
		mountPath := filepath.Join(rootTemplate, strings.TrimPrefix(target, "/"))
		if info, err := os.Stat(m.Source); err == nil && !info.IsDir() {
			if err := os.MkdirAll(filepath.Dir(mountPath), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(mountPath, nil, 0o600); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(mountPath, 0o755); err != nil {
			return err
		}
	}
	for target := range extraROBindings {
		if err := os.MkdirAll(filepath.Join(rootTemplate, strings.TrimPrefix(target, "/")), 0o755); err != nil {
			return err
		}
	}
	for target := range cacheOverlayMounts {
		if err := os.MkdirAll(filepath.Join(rootTemplate, strings.TrimPrefix(target, "/")), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// buildTestBwrapArgs constructs bwrap flags that mirror s4fs-ns isolation:
// read-only root, minimal system libraries, NETWORK_MODE_NONE (--unshare-net),
// isolated PID/UTS/IPC namespaces, cleared environment, and explicit mounts.
func buildTestBwrapArgs(
	rootTemplate string,
	wsDir string,
	outDir string,
	bldrBinDir string,
	sdkDir string,
	sdkIsOverlay bool,
	extraROBindings map[string]string,
	cacheOverlayMounts map[string]string,
	directBindMounts map[string]os_container.MountSpec,
	spec *forge_sandbox.SandboxSpec,
) []string {
	// Bind an empty read-only root template so writes outside /workspace, /out,
	// and /tmp fail closed with EROFS.
	args := []string{
		"--ro-bind", rootTemplate, "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--unshare-net",
		"--unshare-pid",
		"--unshare-uts",
		"--unshare-ipc",
		"--die-with-parent",
		"--new-session",
	}

	// Bind minimal read-only OS runtime directories required to execute binaries.
	for _, sysDir := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64"} {
		if info, err := os.Stat(sysDir); err == nil && info.IsDir() {
			args = append(args, "--ro-bind", sysDir, sysDir)
		}
	}
	for _, etcPath := range []string{"/etc/alternatives", "/etc/ld.so.cache", "/etc/ssl"} {
		if _, err := os.Stat(etcPath); err == nil {
			args = append(args, "--ro-bind", etcPath, etcPath)
		}
	}
	for _, target := range slices.Sorted(maps.Keys(extraROBindings)) {
		args = append(args, "--ro-bind", extraROBindings[target], target)
	}
	if bldrBinDir != "" {
		args = append(args, "--ro-bind", bldrBinDir, "/opt/bldr")
	}
	if sdkDir != "" {
		if sdkIsOverlay {
			args = append(args, "--overlay-src", sdkDir, "--tmp-overlay", "/sdk")
		} else {
			args = append(args, "--ro-bind", sdkDir, "/sdk")
		}
	}
	for _, target := range slices.Sorted(maps.Keys(cacheOverlayMounts)) {
		args = append(args, "--overlay-src", cacheOverlayMounts[target], "--tmp-overlay", target)
	}

	// Bind validated direct mounts (such as the NETWORK_MODE_SPACE_ONLY socket dir).
	for _, target := range slices.Sorted(maps.Keys(directBindMounts)) {
		m := directBindMounts[target]
		if m.ReadOnly {
			args = append(args, "--ro-bind", m.Source, target)
		} else {
			args = append(args, "--bind", m.Source, target)
		}
	}

	// Bind ephemeral CoW /workspace and optional writable /out, clear host env,
	// and append only spec.Env and the requested command.
	args = append(args, "--bind", wsDir, "/workspace")
	if outDir != "" {
		args = append(args, "--bind", outDir, "/out")
	}
	args = append(args,
		"--chdir", spec.GetWorkdir(),
		"--clearenv",
	)
	for _, k := range slices.Sorted(maps.Keys(spec.GetEnv())) {
		args = append(args, "--setenv", k, spec.GetEnv()[k])
	}
	args = append(args, "--")
	args = append(args, spec.GetEntrypoint()...)
	args = append(args, spec.GetArgs()...)
	return args
}

// copyHostDirToCursor copies regular files, directories, and symlinks written
// inside outDir into outCursor without taking ownership of or releasing outCursor.
func copyHostDirToCursor(ctx context.Context, outDir string, outCursor unixfs.FSCursor) error {
	return copyDirRecursiveCursor(ctx, outDir, outCursor)
}

// copyDirRecursiveCursor walks hostDir and recreates its entries inside destCursor,
// refreshing GetCursorOps after each mutation so generation bumps stay valid.
func copyDirRecursiveCursor(ctx context.Context, hostDir string, destCursor unixfs.FSCursor) error {
	// List entries in sorted order so cursor population is deterministic.
	entries, err := os.ReadDir(hostDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	now := time.Now()
	for _, entry := range entries {
		name := entry.Name()
		fullPath := filepath.Join(hostDir, name)
		info, err := os.Lstat(fullPath)
		if err != nil {
			return err
		}
		destOps, err := destCursor.GetCursorOps(ctx)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(fullPath)
			if err != nil {
				return err
			}
			isAbs := strings.HasPrefix(target, "/")
			parts := strings.Split(strings.TrimPrefix(target, "/"), "/")
			if err := destOps.Symlink(ctx, false, name, parts, isAbs, now); err != nil {
				return err
			}
			continue
		}
		if info.IsDir() {
			if err := destOps.Mknod(ctx, false, []string{name}, unixfs.NewFSCursorNodeType_Dir(), info.Mode().Perm(), now); err != nil {
				return err
			}
			destOps, err = destCursor.GetCursorOps(ctx)
			if err != nil {
				return err
			}
			sub, err := destOps.Lookup(ctx, name)
			if err != nil {
				return err
			}
			err = copyDirRecursiveCursor(ctx, fullPath, sub)
			sub.Release()
			if err != nil {
				return err
			}
			continue
		}
		f, err := os.Open(fullPath)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(f)
		_ = f.Close()
		if readErr != nil {
			return readErr
		}
		if err := destOps.MknodWithContent(
			ctx,
			name,
			unixfs.NewFSCursorNodeType_File(),
			int64(len(data)),
			bytes.NewReader(data),
			info.Mode().Perm(),
			now,
		); err != nil {
			return err
		}
	}
	return nil
}

// _ is a type assertion
var _ forge_sandbox.SandboxRuntime = (*namespaceBuildRuntime)(nil)
