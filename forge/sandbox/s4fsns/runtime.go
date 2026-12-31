//go:build !tinygo && !js && !wasip1

// Package sandbox_s4fsns implements the Linux s4fs namespace SandboxRuntime
// adapter over os/container and db/unixfs/overlay with zero host temp-dir
// copies of the root filesystem.
package sandbox_s4fsns

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/os/boot"
	os_container "github.com/s4wave/spacewave/os/container"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// abiVersion identifies the checkpoint ABI version of the s4fs-ns adapter.
const abiVersion = "s4fs-ns-v1"

const (
	// GuestBridgeRunDir is where the runtime binds its host run directory
	// inside the container unless the spec names its own guest_bridge_socket.
	GuestBridgeRunDir = "/run/spacewave"
	// GuestBridgeSocketName is the GuestBridge socket file in GuestBridgeRunDir.
	// The workload serves it, for example with
	// spacewave-guestbridge --unix-socket /run/spacewave/guestbridge.sock.
	GuestBridgeSocketName = "guestbridge.sock"
)

// execFunc is the injectable Linux namespace runner seam used for tests.
type execFunc func(
	ctx context.Context,
	spec *os_container.ContainerSpec,
	rootCursor unixfs.FSCursor,
	upperCursor unixfs.FSCursor,
	mountDir string,
) (*os_container.ExecResult, error)

// instance tracks one running s4fs-ns container execution and its teardown.
type instance struct {
	// cancel terminates the container execution context.
	cancel context.CancelFunc
	// mountDir is the per-runtime s4fs mountpoint directory removed after stop.
	mountDir string
	// runDir is the host directory bound at GuestBridgeRunDir, removed after stop.
	runDir string
	// bridgeSocket is the private Unix domain socket for GuestBridge Attach.
	bridgeSocket string
	// gpuCardReserved records whether a GPU card was reserved for VAAPI encode.
	gpuCardReserved bool
	// reservationKey is the Forge Reservation object key backing this run.
	reservationKey string
	// executionKey is the Execution holder key backing this run.
	executionKey string
	// generation is the fenced Reservation generation.
	generation uint64
	// overlay tracks the optional Hydra CoW overlay for O(1) Snapshot/Restore.
	overlay *checkpoint.OverlayCheckpoint
	// specDigest records the SandboxSpec digest for committed checkpoints.
	specDigest string
	// done closes once runNamespace and its unmount-before-close defer finish.
	done chan struct{}
	// mtx guards result, runErr, bridgeClient, stopped, and parentCheckpointKey.
	mtx sync.Mutex
	// result holds the completed ExecResult once done closes.
	result *os_container.ExecResult
	// runErr holds the error returned by runNamespace.
	runErr error
	// bridgeClient caches the single persistent muxed GuestBridge client.
	bridgeClient *guestbridge_host.Client
	// stopped means Stop closed bridgeClient, so no new one may be stored.
	stopped bool
	// gitDone closes when the Git socket is closed and its last call has ended.
	// It is nil without Git RPCs and does not change after Start.
	gitDone chan struct{}
	// parentCheckpointKey tracks the most recent checkpoint key for lineage.
	parentCheckpointKey string
}

// Runtime implements forge_sandbox.SandboxRuntime using Linux s4fs namespaces.
type Runtime struct {
	// mountBaseDir is the parent directory for ephemeral s4fs mountpoints.
	mountBaseDir string
	// consent checks local DevicePolicy before starting a sandbox.
	consent forge_sandbox.PolicyConsent
	// hostPaths is the Device's allowlist of host paths a sandbox may bind.
	hostPaths *sandbox_mountpolicy.HostPaths
	// execFn executes the container; defaults to runNamespace.
	execFn execFunc
	// hostCheck reports ErrBackendUnavailable when this process cannot run
	// s4fs-ns containers; defaults to checkHost. Nil skips the check.
	hostCheck func() error

	// mtx guards checkpointStore, starting and instances.
	mtx sync.Mutex
	// checkpointStore holds optional Hydra/World handles for Snapshot/Restore.
	checkpointStore *checkpoint.Store
	// starting holds the runtime IDs of launches in progress.
	starting map[string]struct{}
	// instances maps runtime IDs to running s4fs-ns instances.
	instances map[string]*instance
}

// NewRuntime constructs an s4fs-ns SandboxRuntime adapter storing per-instance
// mountpoints under mountBaseDir.
func NewRuntime(mountBaseDir string, consent forge_sandbox.PolicyConsent) *Runtime {
	return NewRuntimeWithConfig(Config{
		MountBaseDir: mountBaseDir,
		Consent:      consent,
	})
}

// NewRuntimeWithConfig constructs an s4fs-ns SandboxRuntime adapter from cfg.
func NewRuntimeWithConfig(cfg Config) *Runtime {
	mountBaseDir := cfg.MountBaseDir
	if strings.TrimSpace(mountBaseDir) == "" {
		mountBaseDir = filepath.Join(os.TempDir(), "spacewave-s4fs-ns")
	}
	return &Runtime{
		mountBaseDir:    mountBaseDir,
		consent:         cfg.Consent,
		hostPaths:       cfg.HostPaths,
		execFn:          runNamespace,
		hostCheck:       checkHost,
		checkpointStore: cfg.CheckpointStore,
		starting:        make(map[string]struct{}),
		instances:       make(map[string]*instance),
	}
}

// SetCheckpointStore attaches or replaces the Hydra/World checkpoint store
// used by Snapshot and Restore.
func (r *Runtime) SetCheckpointStore(store *checkpoint.Store) {
	r.mtx.Lock()
	r.checkpointStore = store
	r.mtx.Unlock()
}

// getCheckpointStore returns the currently configured checkpoint store.
func (r *Runtime) getCheckpointStore() *checkpoint.Store {
	r.mtx.Lock()
	store := r.checkpointStore
	r.mtx.Unlock()
	return store
}

// Capabilities advertises the isolation floor and network modes enforced by
// the s4fs-ns adapter.
func (r *Runtime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	store := r.getCheckpointStore()
	return &forge_sandbox.BackendCapabilities{
		BackendId:               forge_sandbox.BackendS4fsNs,
		IsolationFloor:          forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		SupportsGuiWayland:      true,
		SupportsSnapshotRestore: store != nil && store.BucketTemplate != nil,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST,
		},
		AbiVersion:          abiVersion,
		SupportsCacheMounts: true,
	}, nil
}

// CheckHost returns ErrBackendUnavailable when this process cannot run s4fs-ns
// containers (no /dev/s4fs, no CAP_SYS_ADMIN, no cgroup v2 limits, or not
// Linux), so backend selection skips this host and a capable Worker claims the
// sandbox.
func (r *Runtime) CheckHost(_ context.Context, _ *forge_sandbox.SandboxSpec) error {
	if r.hostCheck == nil {
		return nil
	}
	return r.hostCheck()
}

// Start validates the spec, checks DevicePolicy consent, mounts req.RootCursor
// lazily over s4fs with a writable CoW OverlayFSCursor (unless read-only is
// configured), and runs the workload in isolated Linux namespaces.
func (r *Runtime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	return r.startInstance(ctx, req, nil, "")
}

// startInstance launches one s4fs-ns container instance, optionally attaching
// a restored CoW overlay branch and parent checkpoint lineage key.
func (r *Runtime) startInstance(
	ctx context.Context,
	req *forge_sandbox.StartRequest,
	restoredOverlay *checkpoint.OverlayCheckpoint,
	parentCheckpointKey string,
) (*forge_sandbox.StartResult, error) {
	// Validate the start request, capabilities, and local DevicePolicy consent.
	if req == nil || req.Spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if strings.TrimSpace(req.RuntimeID) == "" {
		return nil, errors.New("s4fs-ns: runtime id is required")
	}
	if req.RootCursor == nil {
		return nil, errors.New("s4fs-ns: root cursor is required")
	}
	caps, err := r.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if err := forge_sandbox.ValidateBackendCapabilities(req.Spec, caps); err != nil {
		return nil, err
	}
	if r.consent != nil {
		if err := r.consent.CheckConsent(ctx, req.SpaceID, forge_sandbox.BackendS4fsNs, req.Spec); err != nil {
			return nil, err
		}
	}

	// Refuse when this host cannot run s4fs-ns containers.
	if err := r.CheckHost(ctx, req.Spec); err != nil {
		return nil, err
	}

	// Build the os/container spec and check the bridge socket the spec names
	// before creating anything. The workload may still have to create the socket.
	containerSpec, err := BuildContainerSpec(req, r.hostPaths)
	if err != nil {
		return nil, err
	}
	bridgeSocket := strings.TrimSpace(req.Spec.GetS4FsNs().GetGuestBridgeSocket())
	if bridgeSocket != "" {
		if bridgeSocket, err = r.hostPaths.ResolveNew(bridgeSocket, req.StagedRoots); err != nil {
			return nil, errors.Wrap(err, "s4fs-ns: guest_bridge_socket")
		}
	}

	// Take the runtime ID, which must name no other running instance.
	releaseID, err := r.claimRuntimeID(ctx, req.RuntimeID)
	if err != nil {
		return nil, err
	}
	defer releaseID()

	// Create the per-instance mountpoint.
	mountDir, err := newMountDir(r.mountBaseDir, req.RuntimeID)
	if err != nil {
		return nil, errors.Wrap(err, "create s4fs-ns mountpoint")
	}

	// Keep changes to a read-only host cache beside it. Cursor CoW mounts keep
	// their ephemeral upper layer in memory via NewWritableRootCursor.
	if slices.ContainsFunc(containerSpec.Mounts, func(m os_container.MountSpec) bool { return m.CopyOnWrite && m.Cursor == nil }) {
		containerSpec.ScratchDir = mountDir + scratchSuffix
		if err := os.Mkdir(containerSpec.ScratchDir, 0o700); err != nil {
			removeInstanceDirs(mountDir, "")
			return nil, errors.Wrap(err, "create s4fs-ns scratch directory")
		}
	}

	// Own a host directory for the GuestBridge socket outside the s4fs root and
	// bind it at GuestBridgeRunDir, so the host dials a host inode. The Git
	// socket lives there too. Prepend the mount so child paths such as
	// /run/spacewave/space.sock bind on top instead of being shadowed, and avoid
	// clobbering a Space-only mount that already owns GuestBridgeRunDir directly.
	var existingRunSource string
	for _, m := range containerSpec.Mounts {
		if filepath.Clean(m.Target) == GuestBridgeRunDir {
			existingRunSource = m.Source
			break
		}
	}
	var runDir string
	switch {
	case existingRunSource != "" && req.GitRPC == nil:
		if bridgeSocket == "" {
			bridgeSocket = filepath.Join(existingRunSource, GuestBridgeSocketName)
		}
	case bridgeSocket == "" || req.GitRPC != nil:
		runDir = mountDir + ".run"
		if err := os.Mkdir(runDir, 0o700); err != nil {
			removeInstanceDirs(mountDir, "")
			return nil, errors.Wrap(err, "create s4fs-ns run directory")
		}
		if bridgeSocket == "" {
			bridgeSocket = filepath.Join(runDir, GuestBridgeSocketName)
		}
		runMount := os_container.MountSpec{
			Source:      runDir,
			Target:      GuestBridgeRunDir,
			Mode:        boot.DataMountDirect,
			NoSuidNoDev: true,
		}
		insertAt := len(containerSpec.Mounts)
		for idx, m := range containerSpec.Mounts {
			if strings.HasPrefix(filepath.Clean(m.Target), GuestBridgeRunDir+"/") {
				insertAt = idx
				break
			}
		}
		containerSpec.Mounts = slices.Insert(containerSpec.Mounts, insertAt, runMount)
	}

	// Attach a Hydra CoW OverlayCheckpoint when configured and writable.
	store := r.getCheckpointStore()
	overlay := restoredOverlay
	rootCursor := req.RootCursor
	upperCursor := req.UpperCursor
	if overlay != nil {
		rootCursor = overlay.Cursor()
		upperCursor = nil
	} else if store != nil && store.BucketTemplate != nil && req.UpperCursor == nil && !containerSpec.ReadOnlyRoot {
		overlay, err = checkpoint.NewOverlayCheckpoint(context.WithoutCancel(ctx), req.RootCursor, store.BucketTemplate)
		if err != nil {
			removeInstanceDirs(mountDir, runDir)
			return nil, err
		}
		rootCursor = overlay.Cursor()
		upperCursor = nil
	}

	// Launch the namespace runner under a cancelable lifecycle context and track
	// the instance for fenced Stop, Snapshot, and Reconcile.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	inst := &instance{
		cancel:              cancel,
		mountDir:            mountDir,
		runDir:              runDir,
		bridgeSocket:        bridgeSocket,
		gpuCardReserved:     req.Spec.GetCapabilities().GetGpuCards().GetCount() > 0,
		reservationKey:      req.ReservationObjectKey,
		executionKey:        req.ExecutionObjectKey,
		generation:          req.Generation,
		overlay:             overlay,
		specDigest:          checkpoint.SpecDigest(req.Spec),
		done:                make(chan struct{}),
		parentCheckpointKey: parentCheckpointKey,
	}
	if err := inst.serveGit(runCtx, req); err != nil {
		cancel()
		if overlay != nil && restoredOverlay == nil {
			overlay.Release()
		}
		removeInstanceDirs(mountDir, runDir)
		return nil, err
	}
	r.mtx.Lock()
	r.instances[req.RuntimeID] = inst
	r.mtx.Unlock()

	// Run the Linux namespace container in the background and record its exit
	// and unmount-before-close cleanup facts.
	execRunner := r.execFn
	if execRunner == nil {
		execRunner = runNamespace
	}
	go func() {
		// Execute the container and capture its result before waking waiters.
		// The Git socket closes with it, also when the workload exits by itself.
		defer cancel()
		res, runErr := execRunner(runCtx, containerSpec, rootCursor, upperCursor, mountDir)
		inst.mtx.Lock()
		inst.result = res
		inst.runErr = runErr
		inst.mtx.Unlock()
		close(inst.done)
	}()

	// Return the persisted runtime identity and completion waiter.
	identity := &forge_runtime.BackendRuntimeIdentity{
		Backend:            forge_sandbox.BackendS4fsNs,
		Id:                 req.RuntimeID,
		StopTimeoutSeconds: req.Spec.GetStopTimeoutSeconds(),
	}
	return &forge_sandbox.StartResult{
		Identity: identity,
		Wait: func(waitCtx context.Context) (int, string, error) {
			select {
			case <-inst.done:
				inst.mtx.Lock()
				defer inst.mtx.Unlock()
				if inst.result == nil {
					return -1, "", inst.runErr
				}
				return inst.result.ExitCode, inst.result.Output, inst.runErr
			case <-waitCtx.Done():
				return -1, "", waitCtx.Err()
			}
		},
	}, nil
}

// claimRuntimeID reserves runtimeID for one launch. An instance that is tracked
// under it and still runs keeps it, since Stop could no longer reach that one
// once another took its place. An instance that exited is stopped first, which
// removes what it left. release ends the claim, after which the registered
// instance keeps the id.
func (r *Runtime) claimRuntimeID(ctx context.Context, runtimeID string) (release func(), err error) {
	// Refuse a second launch, and a launch over an instance that still runs.
	r.mtx.Lock()
	_, busy := r.starting[runtimeID]
	inst := r.instances[runtimeID]
	if inst != nil {
		select {
		case <-inst.done:
		default:
			busy = true
		}
	}
	if busy {
		r.mtx.Unlock()
		return nil, errors.Errorf("s4fs-ns: runtime %q is already running", runtimeID)
	}
	r.starting[runtimeID] = struct{}{}
	r.mtx.Unlock()
	release = func() {
		r.mtx.Lock()
		delete(r.starting, runtimeID)
		r.mtx.Unlock()
	}

	// Clean up after an instance that exited without a confirmed stop.
	if inst != nil {
		if _, err := r.Stop(ctx, runtimeID); err != nil {
			release()
			return nil, errors.Wrap(err, "s4fs-ns: stop earlier runtime")
		}
	}
	return release, nil
}

// serveGit serves req.GitRPC on a socket in the run directory until ctx is
// canceled. The socket is open to the host user that runs the container, which
// is root inside it. It does nothing when the sandbox has no Git RPCs.
func (i *instance) serveGit(ctx context.Context, req *forge_sandbox.StartRequest) error {
	// Require the Space that the guest must name in each call.
	if req.GitRPC == nil {
		return nil
	}
	if strings.TrimSpace(req.SpaceID) == "" {
		return errors.New("s4fs-ns: a writable git mount requires the space id")
	}

	// Listen before the workload starts, so its first command can connect.
	addr := &guestbridge.Address{Kind: guestbridge.TransportUnix, SocketPath: filepath.Join(i.runDir, filepath.Base(guestbridge.GitSocketPath))}
	ln, err := addr.Listen()
	if err != nil {
		return err
	}

	// Offer only the Git services, whatever else the handler would execute.
	scope := guestbridge.NewSpaceScope(req.SpaceID, []string{
		s4wave_git.SRPCGitWorktreeResourceServiceServiceID,
		s4wave_git.SRPCGitRepoResourceServiceServiceID,
	}, req.GitRPC)
	server := guestbridge_host.NewSpaceServer(scope)
	done := make(chan struct{})
	i.gitDone = done
	go func() {
		defer close(done)
		_ = server.ServeListener(ctx, ln)
	}()
	return nil
}

// waitEnded waits until the container has ended and no Git call of it can change
// the Space any more, or until ctx is canceled.
func (i *instance) waitEnded(ctx context.Context) error {
	// Wait for the container.
	select {
	case <-i.done:
	case <-ctx.Done():
		return ctx.Err()
	}

	// Wait for the Git calls it started.
	if i.gitDone == nil {
		return nil
	}
	select {
	case <-i.gitDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop cancels the running s4fs-ns container, waits for os/container's
// unmount-before-close teardown and for the running Git calls to complete,
// removes the mountpoint directory, and returns a CleanupReceipt confirming
// RuntimeStopped. The instance stays tracked in r.instances until teardown
// succeeds cleanly so retries never falsely report stopped.
func (r *Runtime) Stop(ctx context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Look up the instance without deleting it yet; stopping an already-cleaned
	// runtime is idempotent.
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if !ok {
		return &forge_runtime.CleanupReceipt{
			RuntimeIdentity: runtimeID,
			RuntimeStopped:  true,
			Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		}, nil
	}

	// Cancel the namespace execution, close any persistent GuestBridge client,
	// and wait for unmount-before-close cleanup.
	inst.mtx.Lock()
	bc := inst.bridgeClient
	inst.bridgeClient = nil
	inst.stopped = true
	inst.mtx.Unlock()
	if bc != nil {
		_ = bc.Close()
	}
	inst.cancel()
	if err := inst.waitEnded(ctx); err != nil {
		return &forge_runtime.CleanupReceipt{
			ReservationObjectKey: inst.reservationKey,
			ExecutionObjectKey:   inst.executionKey,
			RuntimeIdentity:      runtimeID,
			Generation:           inst.generation,
			RuntimeStopped:       false,
			Reason:               forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		}, err
	}

	// Read what the teardown left behind.
	inst.mtx.Lock()
	var cleanupErr, lostWrites string
	var removeCgroup func() error
	if inst.result != nil {
		cleanupErr = inst.result.Cleanup.Error
		lostWrites = inst.result.Cleanup.LostWrites
		removeCgroup = inst.result.Cleanup.RemoveCgroup
	}
	inst.mtx.Unlock()

	// Try again to remove a cgroup the teardown could not. A removed cgroup
	// stays removed, so a concurrent Stop may do the same.
	if removeCgroup != nil {
		if err := removeCgroup(); err != nil {
			cleanupErr = strings.TrimPrefix(cleanupErr+"; remove cgroup: "+err.Error(), "; ")
		}
	}

	// Verify cleanup completed before removing the instance from r.instances.
	if cleanupErr != "" {
		return &forge_runtime.CleanupReceipt{
			ReservationObjectKey: inst.reservationKey,
			ExecutionObjectKey:   inst.executionKey,
			RuntimeIdentity:      runtimeID,
			Generation:           inst.generation,
			RuntimeStopped:       false,
			Reason:               forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		}, errors.Errorf("s4fs-ns cleanup failed: %s", cleanupErr)
	}

	// Release the CoW overlay, remove the mountpoint directory, clear tracking,
	// and confirm stop.
	if inst.overlay != nil {
		inst.overlay.Release()
	}
	removeInstanceDirs(inst.mountDir, inst.runDir)
	r.mtx.Lock()
	if r.instances[runtimeID] == inst {
		delete(r.instances, runtimeID)
	}
	r.mtx.Unlock()
	return &forge_runtime.CleanupReceipt{
		ReservationObjectKey: inst.reservationKey,
		ExecutionObjectKey:   inst.executionKey,
		RuntimeIdentity:      runtimeID,
		Generation:           inst.generation,
		RuntimeStopped:       true,
		Reason:               forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		LostWrites:           lostWrites,
	}, nil
}

// Attach opens a live interactive terminal, headless Wayland virtual display or
// supervised command session over the container's single persistent private Unix
// domain socket GuestBridge connection, dialing a new one after it ends.
func (r *Runtime) Attach(
	ctx context.Context,
	runtimeID string,
	attachment *forge_sandbox.Attachment,
) (*forge_sandbox.AttachSession, error) {
	// Validate the attachment kind and look up the running container instance.
	if attachment == nil || attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_UNKNOWN {
		return nil, errors.New("s4fs-ns: attachment kind is required")
	}
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if !ok {
		return nil, errors.Wrapf(forge_sandbox.ErrRuntimeNotFound, "s4fs-ns runtime %q not found", runtimeID)
	}
	if strings.TrimSpace(inst.bridgeSocket) == "" {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "s4fs-ns instance has no GuestBridge socket")
	}

	// Reuse or dial the instance's persistent muxed GuestBridge client.
	client, err := inst.getOrDialBridge(ctx)
	if err != nil {
		return nil, err
	}

	// Hand out the guest's command service.
	if attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND {
		commands, err := client.OpenCommands(ctx)
		if err != nil {
			return nil, err
		}
		if commands == nil {
			return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "s4fs-ns guest does not supervise commands")
		}
		return &forge_sandbox.AttachSession{
			Kind:     forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND,
			Commands: commands,
		}, nil
	}

	// Open the virtual display or streaming PTY session on the same GuestBridge mux.
	if attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY {
		displayAttach, err := client.OpenDisplayAttachment(
			ctx,
			strings.TrimSpace(attachment.GetName()),
			display_virtual.CompositorConfig{
				Kind:            display_virtual.CompositorWlrootsHeadless,
				GPUCardReserved: inst.gpuCardReserved,
			},
			inst.gpuCardReserved,
			frametrack.Codec_CODEC_JPEG,
		)
		if err != nil {
			return nil, err
		}
		return &forge_sandbox.AttachSession{
			Kind:                forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY,
			DisplaySession:      displayAttach.Session(),
			DisplaySource:       displayAttach.Source(),
			NewDisplayInput:     displayAttach.NewInput,
			ReleaseDisplayInput: displayAttach.ReleaseInput,
			CloseAttachment:     displayAttach.Close,
		}, nil
	}
	if attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_GUEST_BRIDGE {
		return &forge_sandbox.AttachSession{
			Kind:        forge_sandbox.AttachmentKind_ATTACHMENT_KIND_GUEST_BRIDGE,
			GuestClient: client.RPCClient(),
		}, nil
	}
	if attachment.GetKind() != forge_sandbox.AttachmentKind_ATTACHMENT_KIND_TERMINAL {
		return nil, errors.Wrapf(forge_sandbox.ErrUnsupportedOperation, "s4fs-ns unsupported attachment kind %s", attachment.GetKind().String())
	}
	termStream, err := client.AttachTerminal(ctx, &guestbridge.TerminalOpen{
		Cols: 80,
		Rows: 24,
	})
	if err != nil {
		return nil, err
	}
	return &forge_sandbox.AttachSession{
		Kind:   forge_sandbox.AttachmentKind_ATTACHMENT_KIND_TERMINAL,
		Stream: termStream,
	}, nil
}

// getOrDialBridge returns the instance's live GuestBridge client, dialing one
// when none was dialed yet or the last one's connection ended. It returns
// ErrRuntimeNotFound once Stop closed the client.
func (i *instance) getOrDialBridge(ctx context.Context) (*guestbridge_host.Client, error) {
	// Reuse the live client.
	i.mtx.Lock()
	client, stopped := i.bridgeClient, i.stopped
	i.mtx.Unlock()
	if stopped {
		return nil, errors.Wrap(forge_sandbox.ErrRuntimeNotFound, "s4fs-ns runtime stopped")
	}
	if client != nil && !client.Closed() {
		return client, nil
	}

	// Dial outside the lock, then keep whichever live client was stored first,
	// or none when Stop ran meanwhile.
	dialed, err := i.dialBridge(ctx)
	if err != nil {
		return nil, err
	}
	i.mtx.Lock()
	unused := i.bridgeClient
	stopped = i.stopped
	switch {
	case stopped:
		unused = dialed
	case unused != nil && !unused.Closed():
		client, unused = unused, dialed
	default:
		client = dialed
		i.bridgeClient = dialed
	}
	i.mtx.Unlock()

	// Close the client that lost.
	if unused != nil {
		_ = unused.Close()
	}
	if stopped {
		return nil, errors.Wrap(forge_sandbox.ErrRuntimeNotFound, "s4fs-ns runtime stopped")
	}
	return client, nil
}

// dialBridge opens a new GuestBridge connection. A workload can write to the
// socket's directory, so the socket is reached without following links.
func (i *instance) dialBridge(ctx context.Context) (*guestbridge_host.Client, error) {
	// Follow the links that lead to the run directory, which the host created and
	// the workload cannot replace. Start already did so for a socket the spec names,
	// which a sandbox with a run directory can have too.
	socket := i.bridgeSocket
	if filepath.Dir(socket) == i.runDir {
		dir, err := filepath.EvalSymlinks(i.runDir)
		if err != nil {
			return nil, err
		}
		socket = filepath.Join(dir, GuestBridgeSocketName)
	}

	// Dial the socket and start the client on it.
	conn, err := dialBridgeSocket(ctx, socket)
	if err != nil {
		return nil, err
	}
	client, err := guestbridge_host.NewClient(ctx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return client, nil
}

// Snapshot freezes the running container's writable CoW overlay in O(1),
// commits an immutable spacewave/sandbox-checkpoint World object when
// WorldEngine is configured, and returns the snapshot references.
func (r *Runtime) Snapshot(ctx context.Context, runtimeID string) (*forge_sandbox.SnapshotResult, error) {
	// Look up the running container instance and configured checkpoint store.
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	store := r.checkpointStore
	r.mtx.Unlock()
	if !ok {
		return nil, errors.Wrapf(forge_sandbox.ErrRuntimeNotFound, "s4fs-ns runtime %q not found", runtimeID)
	}
	if (store == nil || !store.Configured()) && inst.overlay == nil {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "s4fs-ns snapshots are not configured")
	}
	if inst.overlay == nil {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "s4fs-ns instance has no writable CoW overlay")
	}

	// Freeze the writable CoW upper overlay in O(1) without walking base layers.
	overlayRef, err := inst.overlay.FreezeUpperOverlay(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "s4fs-ns: freeze upper overlay")
	}

	// Persist the immutable spacewave/sandbox-checkpoint World object when wired.
	var cpKey string
	if store != nil && store.WorldEngine != nil {
		cpKey = checkpoint.NewCheckpointKey(runtimeID)
		inst.mtx.Lock()
		parentKey := inst.parentCheckpointKey
		inst.mtx.Unlock()
		cp := &checkpoint.SandboxCheckpoint{
			SpecDigest:          inst.specDigest,
			BackendId:           forge_sandbox.BackendS4fsNs,
			BackendAbiVersion:   abiVersion,
			OverlayRootRef:      overlayRef,
			ParentCheckpointKey: parentKey,
			CreatedAt:           timestamp.New(time.Now().UTC()),
		}
		if err := checkpoint.SaveCheckpoint(ctx, store.WorldEngine, cpKey, cp); err != nil {
			return nil, errors.Wrap(err, "s4fs-ns: save sandbox checkpoint")
		}
		inst.mtx.Lock()
		inst.parentCheckpointKey = cpKey
		inst.mtx.Unlock()
	}

	return &forge_sandbox.SnapshotResult{
		BackendID:      forge_sandbox.BackendS4fsNs,
		AbiVersion:     abiVersion,
		OverlayRootRef: overlayRef.MarshalString(),
		CheckpointKey:  cpKey,
	}, nil
}

// Restore enforces strict backend ABI checking (failing closed with
// ErrAbiMismatch unless DiskOnlyColdBoot is set), loads the SandboxCheckpoint
// from World, mounts a fresh CoW overlay branch without mutating the base
// checkpoint, and starts the restored s4fs-ns container.
func (r *Runtime) Restore(ctx context.Context, req *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	// Enforce the caller-supplied ABI fence before inspecting store state.
	if req != nil && !req.DiskOnlyColdBoot && req.ExpectedAbiVersion != "" && req.ExpectedAbiVersion != abiVersion {
		return nil, errors.Wrapf(forge_sandbox.ErrAbiMismatch, "checkpoint ABI %q != %q", req.ExpectedAbiVersion, abiVersion)
	}

	// Require a configured checkpoint store with WorldEngine and BucketTemplate.
	store := r.getCheckpointStore()
	if store == nil || store.WorldEngine == nil || store.BucketTemplate == nil {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "s4fs-ns checkpoint restore is not configured")
	}
	if req == nil || req.Start == nil || req.Start.Spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if strings.TrimSpace(req.CheckpointKey) == "" {
		return nil, errors.New("s4fs-ns: checkpoint key is required for restore")
	}

	// Load the SandboxCheckpoint from World and validate ABI compatibility.
	cp, err := checkpoint.LoadCheckpoint(ctx, store.WorldEngine, req.CheckpointKey)
	if err != nil {
		return nil, err
	}
	mode := checkpoint.RestoreMode_RESTORE_MODE_FULL
	if req.DiskOnlyColdBoot {
		mode = checkpoint.RestoreMode_RESTORE_MODE_DISK_ONLY_COLD_BOOT
	}
	restorePlan, err := checkpoint.ValidateRestoreABI(cp, forge_sandbox.BackendS4fsNs, abiVersion, mode)
	if err != nil {
		return nil, err
	}

	// Mount a fresh CoW overlay branch over the immutable checkpoint root.
	overlay, err := checkpoint.RestoreOverlay(
		context.WithoutCancel(ctx),
		req.Start.RootCursor,
		store.BucketTemplate,
		restorePlan.OverlayRootRef,
	)
	if err != nil {
		return nil, err
	}

	// Start the restored s4fs-ns container without mutating req.Start.
	startReq := *req.Start
	startReq.RootCursor = overlay.Cursor()
	startReq.UpperCursor = nil
	res, err := r.startInstance(ctx, &startReq, overlay, req.CheckpointKey)
	if err != nil {
		overlay.Release()
		return nil, err
	}
	return res, nil
}

// Reconcile reports whether the persisted s4fs-ns container is still active.
func (r *Runtime) Reconcile(_ context.Context, identity *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	// Require an s4fs-ns runtime identity.
	if identity == nil || identity.GetBackend() != forge_sandbox.BackendS4fsNs {
		return nil, errors.New("s4fs-ns: invalid runtime identity")
	}

	// Report whether the tracked goroutine is still active.
	r.mtx.Lock()
	inst, ok := r.instances[identity.GetId()]
	r.mtx.Unlock()
	if ok {
		select {
		case <-inst.done:
		default:
			return &forge_sandbox.ReconcileResult{Running: true}, nil
		}
	}
	return &forge_sandbox.ReconcileResult{
		Running: false,
		Cleanup: &forge_runtime.CleanupReceipt{
			RuntimeIdentity: identity.GetId(),
			RuntimeStopped:  true,
			Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		},
	}, nil
}

// BuildContainerSpec translates a StartRequest into an os/container
// ContainerSpec honoring Env, WorkDir, Mounts, network isolation, user
// namespaces, CPU and memory limits, cgroup path, and read/write overlay mode. It
// fails when the request names a mount or socket that hostPaths and the mount
// policy do not allow.
func BuildContainerSpec(req *forge_sandbox.StartRequest, hostPaths *sandbox_mountpolicy.HostPaths) (*os_container.ContainerSpec, error) {
	// Validate the request and extract optional s4fs-ns backend settings.
	if req == nil || req.Spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	spec := req.MountedSpec()
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	cfg := spec.GetS4FsNs()
	if err := os_container.ValidateSandboxCgroupPath(cfg.GetCgroupPath()); err != nil {
		return nil, err
	}
	if cfg.GetUnshareUser() {
		return nil, errors.New("s4fs-ns: unshare_user is not supported, since root could then reach the host through the sandbox's mounts")
	}

	// Resolve the image label from SandboxRoot for diagnostics and validation.
	image := "unixfs://root"
	switch src := spec.GetRoot().GetSource().(type) {
	case *forge_sandbox.SandboxRoot_Oci:
		if strings.TrimSpace(src.Oci.GetImageRef()) != "" {
			image = "oci://" + src.Oci.GetImageRef()
		}
	case *forge_sandbox.SandboxRoot_Unixfs:
		if strings.TrimSpace(src.Unixfs.GetObjectKey()) != "" {
			image = "unixfs://" + src.Unixfs.GetObjectKey()
		}
	case *forge_sandbox.SandboxRoot_OsRelease:
		if strings.TrimSpace(src.OsRelease.GetReleaseObjectKey()) != "" {
			image = "os://" + src.OsRelease.GetReleaseObjectKey()
		}
	case *forge_sandbox.SandboxRoot_Host:
		if strings.TrimSpace(src.Host.GetHostPath()) != "" {
			image = "host://" + src.Host.GetHostPath()
		}
	}

	// Build deterministic KEY=VALUE environment entries.
	envKeys := slices.Sorted(maps.Keys(spec.GetEnv()))
	env := make([]string, 0, len(envKeys))
	for _, k := range envKeys {
		env = append(env, k+"="+spec.GetEnv()[k])
	}

	// Translate every mount the Device allows, or refuse the whole request. The
	// workload may write to a host directory, so its files get no special rights.
	allowed, err := sandbox_mountpolicy.Resolve(req, hostPaths)
	if err != nil {
		return nil, errors.Wrap(err, "s4fs-ns")
	}
	mounts := make([]os_container.MountSpec, 0, len(allowed)+1)
	for _, m := range allowed {
		out := os_container.MountSpec{Target: m.Target, ReadOnly: m.ReadOnly, Mode: boot.DataMountDirect}
		switch m.Kind {
		case forge_sandbox.MountKind_MOUNT_KIND_TMPFS:
			out.Tmpfs = true
		case forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR:
			out.Mode = boot.DataMountVolume
			out.Cursor = m.Cursor
		default:
			out.Source = m.HostPath
			out.NoSuidNoDev = true
		}
		if (m.Kind == forge_sandbox.MountKind_MOUNT_KIND_CACHE || m.Kind == forge_sandbox.MountKind_MOUNT_KIND_UNIXFS) && m.ReadOnly {
			// Tools such as Go fail when they cannot write to their cache, and
			// read-only UnixFS mounts keep ephemeral writes out of the Space.
			out.ReadOnly, out.CopyOnWrite = false, true
		}
		mounts = append(mounts, out)
	}

	// Enforce network isolation. A Space-only sandbox reaches one allowed socket.
	var egressAllowlist []string
	switch spec.EffectiveNetworkMode() {
	case forge_sandbox.NetworkMode_NETWORK_MODE_NONE:
	case forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST:
		egressAllowlist = slices.Clone(spec.GetNetworkAllowlist())
	case forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY:
		rawSocketPath := strings.TrimSpace(req.SpaceSocketPath)
		if rawSocketPath == "" && cfg != nil {
			rawSocketPath = strings.TrimSpace(cfg.GetSpaceSocketPath())
		}
		if rawSocketPath == "" {
			return nil, errors.New("s4fs-ns: space_socket_path is required for NETWORK_MODE_SPACE_ONLY")
		}
		socketPath, err := hostPaths.Resolve(rawSocketPath, req.StagedRoots)
		if err != nil {
			return nil, errors.Wrap(err, "s4fs-ns: space_socket_path")
		}
		target := strings.TrimSpace(req.SpaceSocketTarget)
		if target == "" && cfg != nil {
			target = strings.TrimSpace(cfg.GetSpaceSocketTarget())
		}
		if target == "" {
			target = "/run/spacewave/space.sock"
		}
		mounts = append(mounts, os_container.MountSpec{
			Source:      socketPath,
			Target:      target,
			Mode:        boot.DataMountDirect,
			NoSuidNoDev: true,
		})
	default:
		return nil, errors.Wrapf(forge_sandbox.ErrNetworkModeUnsupported, "s4fs-ns does not support %s", spec.EffectiveNetworkMode().String())
	}

	// Populate ContainerSpec with default CLONE_NEWNET (ShareHostNetwork=false)
	// and writable CoW overlay unless ReadOnlyRoot is explicitly set.
	out := &os_container.ContainerSpec{
		Name:             req.RuntimeID,
		Image:            image,
		Entrypoint:       slices.Clone(spec.GetEntrypoint()),
		Args:             slices.Clone(spec.GetArgs()),
		Env:              env,
		WorkDir:          spec.GetWorkdir(),
		Mounts:           mounts,
		ReadOnlyRoot:     cfg.GetReadOnlyRoot(),
		ShareHostNetwork: false,
		EgressAllowlist:  egressAllowlist,
		MilliCPU:         spec.GetMilliCpu(),
		MemoryBytes:      spec.GetMemoryBytes(),
		CgroupPath:       cfg.GetCgroupPath(),
	}
	if spec.GetCapabilities().GetGuiWayland() {
		profile := os_container.DefaultGraphicalProfile()
		profile.Compositor.GPUCardReserved = spec.GetCapabilities().GetGpuCards().GetCount() > 0
		if err := os_container.ApplyGraphicalProfile(out, profile); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// newMountDir creates a mountpoint directory for one run under base. Its random
// name keeps runs with the same runtime ID, such as those of two Spaces, apart.
// Only this user may enter it, or base when this call creates it.
func newMountDir(base, runtimeID string) (string, error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, sanitizeName(runtimeID)+"-*")
}

// scratchSuffix names a run's scratch directory after its mountpoint.
const scratchSuffix = ".scratch"

// removeInstanceDirs removes a run's mountpoint, which must be unmounted, its
// scratch directory, and its run directory when runDir is set.
func removeInstanceDirs(mountDir, runDir string) {
	_ = os.Remove(mountDir)
	_ = os.RemoveAll(mountDir + scratchSuffix)
	if runDir != "" {
		_ = os.RemoveAll(runDir)
	}
}

// sanitizeName replaces path separators so runtimeID maps to a single directory
// entry under mountBaseDir.
func sanitizeName(runtimeID string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_")
	cleaned := r.Replace(strings.TrimSpace(runtimeID))
	if cleaned == "" {
		return "sandbox"
	}
	return cleaned
}

// _ is a type assertion
var _ forge_sandbox.SandboxRuntime = (*Runtime)(nil)
