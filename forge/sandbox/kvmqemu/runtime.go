package sandbox_kvmqemu

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
	"github.com/s4wave/spacewave/db/block"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
)

const (
	// abiVersion identifies the checkpoint ABI version of the kvm-qemu adapter.
	abiVersion = "kvm-qemu-v1"
	// defaultStopTimeout is the grace period before Stop escalates to SIGKILL.
	defaultStopTimeout = 10 * time.Second
	// envRuntimeDir stores the per-instance runtime directory in StopEnv.
	envRuntimeDir = "SPACEWAVE_KVM_RUNTIME_DIR"
	// envPIDFile stores the QEMU pidfile path in StopEnv.
	envPIDFile = "SPACEWAVE_KVM_PIDFILE"
	// envQMPSocket stores the QMP Unix socket path in StopEnv.
	envQMPSocket = "SPACEWAVE_KVM_QMP_SOCKET"
)

// instance tracks one running or adopted kvm-qemu VM and its crash log, QMP,
// plan9fs bridge, and persistent GuestBridge client.
type instance struct {
	// runtimeID is the fenced sandbox runtime identifier.
	runtimeID string
	// reservationKey is the Forge Reservation object key backing this VM.
	reservationKey string
	// executionKey is the Execution holder key backing this VM.
	executionKey string
	// generation is the fenced Reservation generation.
	generation uint64
	// runtimeDir holds qmp.sock, qemu.pid, serial.log, and bridge sockets.
	runtimeDir string
	// qmpSocket is the QMP Unix domain socket path.
	qmpSocket string
	// pidFile is the QEMU pidfile path.
	pidFile string
	// serialLog retains guest console and stderr output across SIGKILL.
	serialLog *SerialLog
	// plan9 closes the optional db/unixfs/plan9fs Unix socket server.
	plan9 *Plan9Bridge
	// overlay tracks the optional Hydra CoW overlay for O(1) Snapshot/Restore.
	overlay *checkpoint.OverlayCheckpoint
	// specDigest records the SandboxSpec digest for committed checkpoints.
	specDigest string
	// vsockCID is the immutable virtio-vsock guest CID assigned to this VM, or 0
	// when GuestBridge uses a private Unix socket.
	vsockCID uint32
	// bridgeAddr is the persistent GuestBridge endpoint (vsock or Unix socket),
	// guarded by mtx once the instance starts.
	bridgeAddr *guestbridge.Address
	// stopTimeout bounds graceful QMP/SIGTERM shutdown before SIGKILL.
	stopTimeout time.Duration
	// gpuCardReserved records whether a GPU card was reserved for VAAPI encode.
	gpuCardReserved bool
	// dbusDaemon is the per-sandbox private dbus-daemon for -display dbus.
	dbusDaemon *ownedChild
	// dbusDisplaySocket is the private Unix socket for QEMU Display1 D-Bus.
	dbusDisplaySocket string
	// dbusRenderNode is the host DRM render node used by spacewave-vaapi-encoder.
	dbusRenderNode string
	// vaapiEncoderPath is the resolved spacewave-vaapi-encoder helper binary.
	vaapiEncoderPath string
	// qemu is the QEMU child of this process, nil for an adopted instance.
	qemu *ownedChild
	// adopted holds the verified QEMU processes of an instance another daemon started.
	adopted []adoptedProcess
	// done closes once QEMU has exited and been reaped (nil for adopted instances).
	done chan struct{}
	// mounts are the guest mounts this process serves, nil when the spec has none.
	mounts *guestMounts
	// stopSem holds one token while a Stop tears the instance down.
	stopSem chan struct{}

	// mtx guards exitCode, waitErr, bridgeClient, stopped, and
	// parentCheckpointKey.
	mtx sync.Mutex
	// exitCode records the QEMU process exit code after exit.
	exitCode int
	// waitErr records any non-ExitError wait failure.
	waitErr error
	// bridgeClient caches the single persistent muxed GuestBridge client.
	bridgeClient *guestbridge_host.Client
	// stopped means Stop closed bridgeClient, so no new one may be stored.
	stopped bool
	// parentCheckpointKey tracks the most recent checkpoint key for lineage.
	parentCheckpointKey string
}

// Runtime implements forge_sandbox.SandboxRuntime for Linux QEMU + KVM virtual
// machines booting Spacewave OS (s4fs-kmod) or stock Linux kernels (plan9fs).
type Runtime struct {
	// baseDir holds per-instance runtime directories (qmp.sock, qemu.pid, serial.log).
	baseDir string
	// consent checks local DevicePolicy before starting a VM.
	consent forge_sandbox.PolicyConsent
	// hostPaths is the Device's allowlist of host paths a VM may bind.
	hostPaths *sandbox_mountpolicy.HostPaths
	// probeHost probes KVM, QEMU, nested KVM, and desktop host lock state.
	probeHost HostProbeFunc
	// renderNode is the DRM render node a guest's display may use, or empty.
	renderNode string
	// migSeq allocates short, collision-free Unix migration socket names.
	migSeq atomic.Uint64

	// mtx guards checkpointStore, starting, instances, and crashLogs.
	mtx sync.Mutex
	// checkpointStore holds optional Hydra/World handles for Snapshot/Restore.
	checkpointStore *checkpoint.Store
	// starting maps in-flight launch runtime directories to their reserved
	// virtio-vsock guest CID (or 0 before reservation or when using Unix sockets).
	starting map[string]uint32
	// instances maps runtime IDs to running or adopted VM instances.
	instances map[string]*instance
	// crashLogs retains serial log paths after Stop so crash logs remain
	// readable even after force-kill and capacity release.
	crashLogs map[string]string
}

// NewRuntime constructs a kvm-qemu SandboxRuntime storing per-instance QMP,
// pidfile, and serial log state under baseDir.
func NewRuntime(baseDir string, consent forge_sandbox.PolicyConsent, probe HostProbeFunc) *Runtime {
	return NewRuntimeWithConfig(Config{
		BaseDir:   baseDir,
		Consent:   consent,
		ProbeHost: probe,
	})
}

// NewRuntimeWithConfig constructs a kvm-qemu SandboxRuntime from cfg.
func NewRuntimeWithConfig(cfg Config) *Runtime {
	// Apply default base directory and host probe settings when omitted.
	baseDir := cfg.BaseDir
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Join(os.TempDir(), "spacewave-kvm-qemu")
	}
	probe := cfg.ProbeHost
	if probe == nil {
		probe = DetectHostCapabilities
	}
	return &Runtime{
		baseDir:         filepath.Clean(baseDir),
		consent:         cfg.Consent,
		hostPaths:       cfg.HostPaths,
		probeHost:       probe,
		renderNode:      cfg.RenderNode,
		checkpointStore: cfg.CheckpointStore,
		starting:        make(map[string]uint32),
		instances:       make(map[string]*instance),
		crashLogs:       make(map[string]string),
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

// Capabilities advertises the kvm-qemu backend, ISOLATION_FLOOR_NATIVE_KVM,
// supported network modes, and snapshot/restore capability. It does not offer
// NETWORK_MODE_ALLOWLIST, because QEMU's user network cannot filter by target.
func (r *Runtime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	hostCaps := r.probeHost()
	store := r.getCheckpointStore()
	return &forge_sandbox.BackendCapabilities{
		BackendId:               forge_sandbox.BackendKvmQemu,
		IsolationFloor:          forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		SupportsGuiWayland:      true,
		SupportsSnapshotRestore: store != nil && store.Configured(),
		SupportsKvmNested:       hostCaps.NestedKVM,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET,
		},
		AbiVersion: abiVersion,
	}, nil
}

// CheckHost returns ErrBackendUnavailable when spec needs KVM and /dev/kvm is
// not read-write for this process or QEMU is missing, and ErrPolicyDenied while
// a desktop host lock is active or when spec names another QEMU than the host's. Selection then skips this host so a capable
// Worker in the Space claims the sandbox. Costs one host probe.
func (r *Runtime) CheckHost(_ context.Context, spec *forge_sandbox.SandboxSpec) error {
	// Refuse while locked, without the QEMU the spec asks for, or without KVM when
	// the spec needs it.
	hostCaps := r.probeHost()
	if hostCaps.DesktopLocked {
		return errors.Wrapf(forge_sandbox.ErrPolicyDenied, "desktop host lock active: %s", hostCaps.DesktopLockReason)
	}
	if _, err := qemuBinary(spec, hostCaps); err != nil {
		return err
	}
	accel := strings.TrimSpace(spec.GetKvmQemu().GetAccel())
	if (accel == "" || accel == "kvm") && !hostCaps.KVMAvailable {
		return errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "kvm-qemu requires accessible %s", defaultKVMDevicePath)
	}
	return nil
}

// Start validates the spec, checks DevicePolicy consent and desktop host lock,
// starts any plan9fs bridge, launches QEMU in its own process group with QMP,
// pidfile, and serial crash log capture, and returns its persisted
// BackendRuntimeIdentity.
func (r *Runtime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	res, _, err := r.startInstance(ctx, req, nil, "", false)
	return res, err
}

// startInstance launches one kvm-qemu VM instance, optionally attaching a
// restored CoW overlay branch and -incoming defer for live RAM migration. The
// caller keeps ownership of restoredOverlay when the launch fails.
func (r *Runtime) startInstance(
	ctx context.Context,
	req *forge_sandbox.StartRequest,
	restoredOverlay *checkpoint.OverlayCheckpoint,
	parentCheckpointKey string,
	incomingDefer bool,
) (_ *forge_sandbox.StartResult, _ *instance, retErr error) {
	// Validate context, capabilities, local DevicePolicy consent, and host KVM readiness.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if req == nil || req.Spec == nil {
		return nil, nil, forge_sandbox.ErrSpecRequired
	}
	if strings.TrimSpace(req.RuntimeID) == "" {
		return nil, nil, errors.New("kvm-qemu: runtime id is required")
	}
	caps, err := r.Capabilities(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := forge_sandbox.ValidateBackendCapabilities(req.Spec, caps); err != nil {
		return nil, nil, err
	}
	if r.consent != nil {
		if err := r.consent.CheckConsent(ctx, req.SpaceID, forge_sandbox.BackendKvmQemu, req.Spec); err != nil {
			return nil, nil, err
		}
	}

	// Undo every step below when a later one fails.
	var undo []func()
	defer func() {
		if retErr == nil {
			return
		}
		for _, fn := range slices.Backward(undo) {
			fn()
		}
	}()

	// Refuse a host path the Device does not allow before anything runs. QEMU gets
	// only resolved paths.
	mounts, err := openGuestMounts(req, r.hostPaths)
	if err != nil {
		return nil, nil, err
	}
	undo = append(undo, mounts.release)
	hostCaps := r.probeHost()
	hostCaps.RenderNode = r.renderNode
	launchReq, err := resolveHostPaths(req, r.hostPaths, hostCaps)
	if err != nil {
		return nil, nil, err
	}

	// Take the runtime directory, which must hold no other live VM.
	runtimeDir, err := ensureRuntimeDir(r.baseDir, req.RuntimeID)
	if err != nil {
		return nil, nil, err
	}
	table, releaseDir, err := r.claimRuntimeDir(ctx, req.RuntimeID, runtimeDir)
	if err != nil {
		return nil, nil, err
	}
	defer releaseDir()

	// Reserve a collision-free vsock CID across /proc, live instances, and
	// concurrent launches before building the launch plan.
	cidsInUse := r.reserveLaunchCIDs(req.RuntimeID, runtimeDir, launchReq.Spec, table)
	plan, err := buildLaunchPlan(launchReq, runtimeDir, hostCaps, cidsInUse)
	if err != nil {
		return nil, nil, err
	}
	plan.Args = append(plan.Args, "-name", ownerTag(req.RuntimeID))
	if incomingDefer {
		plan.Args = append(plan.Args, "-incoming", "defer")
	}

	// Attach a Hydra CoW OverlayCheckpoint when a bucket template is configured
	// and the caller did not supply a restored overlay or explicit upper cursor.
	store := r.getCheckpointStore()
	overlay := restoredOverlay
	if overlay == nil && store != nil && store.BucketTemplate != nil && req.UpperCursor == nil {
		overlay, err = checkpoint.NewOverlayCheckpoint(context.WithoutCancel(ctx), req.RootCursor, store.BucketTemplate)
		if err != nil {
			return nil, nil, err
		}
		undo = append(undo, overlay.Release)
	}

	// Start the db/unixfs/plan9fs Unix socket server when booting a stock kernel
	// with a UnixFS/OCI RootCursor or CoW overlay.
	var p9 *Plan9Bridge
	if plan.MountTransport == MountTransportPlan9FS {
		rootCursor := req.RootCursor
		upperCursor := req.UpperCursor
		if overlay != nil {
			rootCursor = overlay.Cursor()
			upperCursor = nil
		}
		if rootCursor != nil {
			p9, err = StartPlan9Bridge(ctx, plan.Plan9SocketPath, rootCursor, upperCursor)
			if err != nil {
				return nil, nil, err
			}
			undo = append(undo, func() { _ = p9.Close() })
		}
	}

	// Start the per-sandbox private dbus-daemon before QEMU when zero-copy
	// D-Bus DMA-BUF display capture is enabled.
	var dbusDaemon *ownedChild
	if plan.DBusDisplaySocket != "" {
		dbusDaemon, err = startPrivateDBusDaemon(plan.RuntimeDir, plan.DBusDisplaySocket)
		if err != nil {
			return nil, nil, err
		}
		undo = append(undo, dbusDaemon.kill)
	}

	// Tee QEMU stdout and stderr into the serial ring log and caller streams.
	serialLog := NewSerialLog(plan.SerialLogPath, defaultSerialRingBytes)
	cmd := exec.Command(plan.QemuPath, plan.Args...) //nolint:gosec // QEMU path and argv validated by buildLaunchPlan
	stdoutWriters := []io.Writer{serialLog}
	if req.Stdout != nil {
		stdoutWriters = append(stdoutWriters, req.Stdout)
	}
	stderrWriters := []io.Writer{serialLog}
	if req.Stderr != nil {
		stderrWriters = append(stderrWriters, req.Stderr)
	}
	cmd.Stdout = io.MultiWriter(stdoutWriters...)
	cmd.Stderr = io.MultiWriter(stderrWriters...)

	// Start QEMU as a child that cannot outlive this daemon.
	qemu, err := startOwnedChild(cmd)
	if err != nil {
		return nil, nil, errors.Wrap(err, "kvm-qemu: start qemu process")
	}

	// Persist the pidfile and verified owner identity record for post-crash sweeps.
	_ = os.WriteFile(plan.PIDFilePath, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600)
	_ = writeOwnerRecord(plan.RuntimeDir, req.RuntimeID, cmd.Process.Pid)

	// Register the live instance for Stop, Attach, Snapshot, and Reconcile.
	stopTimeout := defaultStopTimeout
	if secs := req.Spec.GetStopTimeoutSeconds(); secs > 0 {
		stopTimeout = time.Duration(secs) * time.Second
	}
	inst := &instance{
		runtimeID:           req.RuntimeID,
		reservationKey:      req.ReservationObjectKey,
		executionKey:        req.ExecutionObjectKey,
		generation:          req.Generation,
		runtimeDir:          plan.RuntimeDir,
		qmpSocket:           plan.QMPSocketPath,
		pidFile:             plan.PIDFilePath,
		serialLog:           serialLog,
		plan9:               p9,
		overlay:             overlay,
		specDigest:          checkpoint.SpecDigest(req.Spec),
		vsockCID:            plan.GuestBridgeAddr.CID,
		bridgeAddr:          plan.GuestBridgeAddr,
		stopTimeout:         stopTimeout,
		gpuCardReserved:     req.Spec.GetCapabilities().GetGpuCards().GetCount() > 0,
		dbusDaemon:          dbusDaemon,
		dbusDisplaySocket:   plan.DBusDisplaySocket,
		dbusRenderNode:      plan.DBusRenderNode,
		vaapiEncoderPath:    plan.VAAPIEncoderPath,
		qemu:                qemu,
		done:                make(chan struct{}),
		mounts:              mounts,
		stopSem:             make(chan struct{}, 1),
		parentCheckpointKey: parentCheckpointKey,
	}
	r.mtx.Lock()
	r.instances[req.RuntimeID] = inst
	r.crashLogs[req.RuntimeID] = plan.SerialLogPath
	r.mtx.Unlock()

	// Serve the guest mounts for as long as the VM runs. The caller need not wait
	// for the guest to boot; Attach waits for the mounts instead.
	mountCtx, cancelMounts := context.WithCancel(context.WithoutCancel(ctx))
	mounts.start(mountCtx, inst)

	// Record QEMU's exit and wake every waiter, retaining crash logs even after
	// SIGKILL.
	go func() {
		// Stop serving the mounts once QEMU has gone.
		<-qemu.done
		cancelMounts()

		// Read the exit code, or keep an error that is not an exit status.
		exitCode := 0
		var recordedErr error
		if qemu.waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(qemu.waitErr, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else {
				exitCode = -1
				recordedErr = qemu.waitErr
			}
		}

		// Prefer the mount failure that got the VM killed.
		if err := mounts.failure(); err != nil {
			exitCode = -1
			recordedErr = err
		}

		// Publish the result to every waiter.
		inst.mtx.Lock()
		inst.exitCode = exitCode
		inst.waitErr = recordedErr
		inst.mtx.Unlock()
		close(inst.done)
	}()

	// Return the durable BackendRuntimeIdentity and completion waiter.
	identity := &forge_runtime.BackendRuntimeIdentity{
		Backend:     forge_sandbox.BackendKvmQemu,
		Id:          req.RuntimeID,
		StopCommand: plan.QemuPath,
		StopEnv: []string{
			envRuntimeDir + "=" + plan.RuntimeDir,
			envPIDFile + "=" + plan.PIDFilePath,
			envQMPSocket + "=" + plan.QMPSocketPath,
		},
		StopTimeoutSeconds: req.Spec.GetStopTimeoutSeconds(),
	}
	return &forge_sandbox.StartResult{
		Identity: identity,
		Wait: func(waitCtx context.Context) (int, string, error) {
			select {
			case <-inst.done:
				inst.mtx.Lock()
				code, werr := inst.exitCode, inst.waitErr
				inst.mtx.Unlock()
				return code, string(inst.serialLog.Snapshot()), werr
			case <-waitCtx.Done():
				return -1, string(inst.serialLog.Snapshot()), waitCtx.Err()
			}
		},
	}, inst, nil
}

// claimRuntimeDir reserves runtimeDir for one launch and returns the process
// table it checked. It first stops an orphan of an earlier daemon that still runs
// there, and fails while a VM with a live owner does. release ends the claim,
// after which the registered instance protects the directory.
func (r *Runtime) claimRuntimeDir(ctx context.Context, runtimeID, runtimeDir string) (table map[int]hostProcess, release func(), err error) {
	// Refuse a second launch, and a launch over an instance that still runs.
	r.mtx.Lock()
	_, busy := r.starting[runtimeDir]
	inst := r.instances[runtimeID]
	if busy || (inst != nil && !inst.hasExited()) {
		r.mtx.Unlock()
		return nil, nil, errors.Errorf("kvm-qemu: runtime %q is already running", runtimeID)
	}
	r.starting[runtimeDir] = 0
	r.mtx.Unlock()
	release = func() {
		r.mtx.Lock()
		delete(r.starting, runtimeDir)
		r.mtx.Unlock()
	}

	// Look for a QEMU that the table still ties to this directory.
	table, err = readProcessTable()
	if err != nil {
		release()
		return nil, nil, errors.Wrap(err, "kvm-qemu: read process table")
	}
	leftover := inst != nil
	for _, p := range findQemu(table, filepath.Join(runtimeDir, "qemu.pid")) {
		if !isOrphan(table, p) {
			release()
			return nil, nil, errors.Errorf("kvm-qemu: runtime directory %s is in use by process %d", runtimeDir, p.pid)
		}
		leftover = true
	}

	// Stop what an earlier run left, so the new VM gets its disk and sockets.
	if leftover {
		if _, err := r.Stop(ctx, runtimeID); err != nil {
			release()
			return nil, nil, errors.Wrap(err, "kvm-qemu: stop earlier runtime")
		}
	}
	return table, release, nil
}

// reserveLaunchCIDs returns the set of vsock CIDs already held by host QEMU
// processes, tracked instances, or concurrent launches, and atomically records
// the CID that buildLaunchPlan will assign to runtimeDir under r.mtx.
func (r *Runtime) reserveLaunchCIDs(
	runtimeID string,
	runtimeDir string,
	spec *forge_sandbox.SandboxSpec,
	table map[int]hostProcess,
) map[uint32]struct{} {
	// Start from host /proc CIDs, then merge in-memory instances and launches.
	inUse := vsockCIDsInUse(table)
	r.mtx.Lock()
	defer r.mtx.Unlock()
	for _, inst := range r.instances {
		if inst != nil && inst.vsockCID != 0 {
			inUse[inst.vsockCID] = struct{}{}
		}
	}
	for dir, cid := range r.starting {
		if dir != runtimeDir && cid != 0 {
			inUse[cid] = struct{}{}
		}
	}

	// Reserve the deterministic or explicit CID when this VM uses virtio-vsock.
	cfg := spec.GetKvmQemu()
	if strings.TrimSpace(cfg.GetGuestBridgeSocket()) == "" {
		cid := cfg.GetVsockCid()
		if cid == 0 {
			cid = chooseVsockCID(runtimeID, inUse)
		}
		r.starting[runtimeDir] = cid
	}
	return inUse
}

// Stop attempts graceful QMP system_powerdown and quit, escalates to SIGTERM
// and SIGKILL on deadline, waits for confirmed process exit and socket/mount
// cleanup, retains instance tracking on failure, and emits CleanupReceipt with
// RuntimeStopped=true only after teardown completes.
func (r *Runtime) Stop(ctx context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Look up the tracked instance or recover one that another daemon started.
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if !ok {
		recovered, err := r.loadPersistedInstance(runtimeID, "")
		if err != nil {
			return &forge_runtime.CleanupReceipt{
				RuntimeIdentity: runtimeID,
				Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
			}, err
		}
		if recovered == nil {
			return &forge_runtime.CleanupReceipt{
				RuntimeIdentity: runtimeID,
				RuntimeStopped:  true,
				Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
			}, nil
		}
		inst = r.trackRecovered(recovered)
	}
	receipt := func(stopped bool) *forge_runtime.CleanupReceipt {
		return &forge_runtime.CleanupReceipt{
			ReservationObjectKey: inst.reservationKey,
			ExecutionObjectKey:   inst.executionKey,
			RuntimeIdentity:      runtimeID,
			Generation:           inst.generation,
			RuntimeStopped:       stopped,
			Reason:               forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		}
	}

	// Let one caller tear the instance down. A later one finds it gone. Take a free
	// turn even when ctx has ended, because a canceled walk must still stop its VM.
	select {
	case inst.stopSem <- struct{}{}:
	default:
		select {
		case inst.stopSem <- struct{}{}:
		case <-ctx.Done():
			return receipt(false), ctx.Err()
		}
	}
	defer func() { <-inst.stopSem }()

	// Report the instance stopped when the earlier caller removed it.
	r.mtx.Lock()
	current := r.instances[runtimeID]
	r.mtx.Unlock()
	if current != inst {
		return receipt(true), nil
	}

	// Terminate the QEMU process via QMP first, escalating to SIGTERM/SIGKILL.
	if err := r.stopInstanceProcess(ctx, inst); err != nil {
		return receipt(false), err
	}

	// Mark the instance stopped and clear its GuestBridge address before closing.
	inst.mtx.Lock()
	bc := inst.bridgeClient
	inst.bridgeClient = nil
	inst.bridgeAddr = nil
	inst.stopped = true
	inst.mtx.Unlock()

	// Close GuestBridge, the guest mounts, and plan9fs before tearing down
	// overlays and sockets.
	if bc != nil {
		_ = bc.Close()
	}
	inst.mounts.release()
	if inst.plan9 != nil {
		_ = inst.plan9.Close()
	}

	// Release CoW overlays, stop the private dbus-daemon, and remove transient
	// sockets while keeping serial.log intact for crash inspection.
	if inst.overlay != nil {
		inst.overlay.Release()
	}
	if inst.qemu == nil {
		killRuntimeDBusDaemon(inst.runtimeDir)
	}
	inst.dbusDaemon.kill()
	cleanupRuntimeSockets(inst.runtimeDir, inst.qmpSocket, inst.pidFile)

	// Clear tracking now that the process is confirmed gone.
	r.mtx.Lock()
	delete(r.instances, runtimeID)
	if inst.serialLog != nil && inst.serialLog.filePath != "" {
		r.crashLogs[runtimeID] = inst.serialLog.filePath
	}
	r.mtx.Unlock()
	return receipt(true), nil
}

// trackRecovered registers a recovered instance and returns the tracked one,
// which is an earlier one when another caller recovered it first.
func (r *Runtime) trackRecovered(inst *instance) *instance {
	// Keep the instance another caller recovered first.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if tracked, ok := r.instances[inst.runtimeID]; ok {
		return tracked
	}

	// Track this one and its crash log.
	r.instances[inst.runtimeID] = inst
	r.crashLogs[inst.runtimeID] = inst.serialLog.filePath
	return inst
}

// stopInstanceProcess orchestrates QMP graceful shutdown -> SIGTERM -> SIGKILL
// and waits for confirmed process exit. A canceled ctx skips the graceful steps
// and still force-kills and confirms.
func (r *Runtime) stopInstanceProcess(ctx context.Context, inst *instance) error {
	// Return immediately if the tracked process has already exited.
	if inst.hasExited() {
		return nil
	}

	// Attempt a graceful QMP system_powerdown and quit.
	grace := inst.stopTimeout
	if grace <= 0 {
		grace = defaultStopTimeout
	}
	stepGrace := max(min(grace/2, 2*time.Second), 150*time.Millisecond)
	if inst.qmpSocket != "" {
		qmpCtx, cancelQMP := context.WithTimeout(ctx, stepGrace)
		if client, err := DialQMP(qmpCtx, inst.qmpSocket); err == nil {
			_ = client.SystemPowerdown(qmpCtx)
			if !inst.waitExit(ctx, stepGrace/2) {
				_ = client.Quit(qmpCtx)
				inst.waitExit(ctx, stepGrace/2)
			}
			_ = client.Close()
		}
		cancelQMP()
	}

	// Escalate to SIGTERM on the QEMU process group.
	if inst.hasExited() {
		return nil
	}
	inst.signal(syscall.SIGTERM)
	if inst.waitExit(ctx, stepGrace) {
		return nil
	}

	// Force-kill, and confirm the exit even when ctx has ended: a killed process
	// is gone within moments, and only a confirmed exit may release capacity.
	inst.signal(syscall.SIGKILL)
	if inst.waitExit(context.WithoutCancel(ctx), 2*time.Second) {
		return nil
	}
	return errors.Errorf("kvm-qemu: runtime %s did not exit after SIGKILL", inst.runtimeID)
}

// Attach opens a live terminal, headless Wayland virtual display or supervised
// command session over the instance's single persistent muxed GuestBridge
// connection (virtio-vsock or private Unix socket), dialing a new one after it
// ends.
func (r *Runtime) Attach(
	ctx context.Context,
	runtimeID string,
	attachment *forge_sandbox.Attachment,
) (*forge_sandbox.AttachSession, error) {
	// Validate the attachment kind and look up the running instance.
	if attachment == nil || attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_UNKNOWN {
		return nil, errors.New("kvm-qemu: attachment kind is required")
	}
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if !ok {
		return nil, errors.Wrapf(forge_sandbox.ErrRuntimeNotFound, "kvm-qemu runtime %q not found", runtimeID)
	}
	if inst.isStopped() || inst.qemu == nil || inst.hasExited() {
		return nil, errors.Wrapf(forge_sandbox.ErrRuntimeNotFound, "kvm-qemu runtime %q is not running", runtimeID)
	}

	// Wait until the guest has every mount its spec asked for, so no session sees
	// a guest without its app build.
	if err := inst.mounts.wait(ctx, inst); err != nil {
		return nil, err
	}

	// Prefer host-side zero-copy QEMU D-Bus DMA-BUF -> VA-API display capture
	// and direct D-Bus input whenever this VM was launched with -display dbus.
	if attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY &&
		inst.dbusDisplaySocket != "" && inst.vaapiEncoderPath != "" {
		return openDBusDisplayAttachment(ctx, inst.dbusDisplaySocket, inst.dbusRenderNode, inst.vaapiEncoderPath)
	}

	// Require a GuestBridge address for terminal or fallback display attachments.
	inst.mtx.Lock()
	hasBridgeAddr := inst.bridgeAddr != nil
	inst.mtx.Unlock()
	if !hasBridgeAddr {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "kvm-qemu instance has no GuestBridge address")
	}

	// Reuse or dial the instance's single persistent muxed GuestBridge client.
	client, err := inst.getOrDialBridge(ctx)
	if err != nil {
		return nil, err
	}
	if attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND {
		commands, err := client.OpenCommands(ctx)
		if err != nil {
			return nil, err
		}
		if commands == nil {
			return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "kvm-qemu guest does not supervise commands")
		}
		return &forge_sandbox.AttachSession{
			Kind:     forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND,
			Commands: commands,
		}, nil
	}

	// Open the virtual display or streaming PTY session on the same mux.
	if attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY {
		displayAttach, err := client.OpenDisplayAttachment(
			ctx,
			strings.TrimSpace(attachment.GetName()),
			display_virtual.CompositorConfig{
				Kind:            display_virtual.CompositorWlrootsHeadless,
				GPUCardReserved: inst.gpuCardReserved,
			},
			inst.gpuCardReserved,
			frametrack.Codec_CODEC_H264_AVC,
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
		return nil, errors.Wrapf(forge_sandbox.ErrUnsupportedOperation, "kvm-qemu unsupported attachment kind %s", attachment.GetKind().String())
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

// Snapshot pauses guest execution via QMP when RAM streaming is configured,
// freezes the writable CoW overlay in O(1), streams VM RAM into bounded Hydra
// blocks, resumes guest execution via QMP cont even on error, and commits an
// immutable SandboxCheckpoint World object when WorldEngine is configured.
func (r *Runtime) Snapshot(ctx context.Context, runtimeID string) (*forge_sandbox.SnapshotResult, error) {
	// Look up the running VM instance and configured checkpoint store.
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	store := r.checkpointStore
	r.mtx.Unlock()
	if !ok {
		return nil, errors.Wrapf(forge_sandbox.ErrRuntimeNotFound, "kvm-qemu runtime %q not found", runtimeID)
	}
	if (store == nil || !store.Configured()) && inst.overlay == nil {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "kvm-qemu snapshots are not configured")
	}

	// Pause guest vCPUs via QMP stop when RAM capture is configured, and
	// guarantee QMP cont resumes the VM even if capture fails.
	blockStore := store.ResolvedBlockStore()
	var qmpClient *QMPClient
	needCont := false
	if blockStore != nil && inst.qmpSocket != "" {
		var err error
		qmpClient, err = DialQMP(ctx, inst.qmpSocket)
		if err != nil {
			return nil, errors.Wrap(err, "kvm-qemu: dial QMP for snapshot")
		}
		defer qmpClient.Close()
		if err := qmpClient.Stop(ctx); err != nil {
			return nil, errors.Wrap(err, "kvm-qemu: pause VM via QMP stop")
		}
		needCont = true
		defer func() {
			if needCont {
				_ = qmpClient.Cont(context.WithoutCancel(ctx))
			}
		}()
	}

	// Freeze the writable CoW overlay in O(1) while guest writes are paused.
	var overlayRef *block.BlockRef
	if inst.overlay != nil {
		var err error
		overlayRef, err = inst.overlay.FreezeUpperOverlay(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "kvm-qemu: freeze upper overlay")
		}
	}

	// Stream VM RAM directly from QMP migration into bounded Hydra block batches.
	var vmStateRef *block.BlockRef
	var vmStateManifest *checkpoint.VmStateManifest
	if qmpClient != nil && blockStore != nil {
		migSock := filepath.Join(inst.runtimeDir, "mig-"+strconv.FormatUint(r.migSeq.Add(1), 10)+".sock")
		qmpStream := checkpoint.NewQMPSnapshotStream(blockStore, store.RAMChunkSize)
		ramStats, err := qmpStream.Capture(ctx, migSock, func(egCtx context.Context, uri string) error {
			return qmpClient.Migrate(egCtx, uri)
		})
		if err != nil {
			return nil, errors.Wrap(err, "kvm-qemu: capture QMP RAM stream")
		}
		vmStateRef = ramStats.ManifestRef
		vmStateManifest = ramStats.Manifest
	}

	// Resume guest execution via QMP cont before committing the World object.
	if needCont {
		needCont = false
		if err := qmpClient.Cont(ctx); err != nil {
			return nil, errors.Wrap(err, "kvm-qemu: resume VM via QMP cont")
		}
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
			BackendId:           forge_sandbox.BackendKvmQemu,
			BackendAbiVersion:   abiVersion,
			OverlayRootRef:      overlayRef,
			VmStateManifestRef:  vmStateRef,
			VmStateManifest:     vmStateManifest,
			ParentCheckpointKey: parentKey,
			CreatedAt:           timestamp.New(time.Now().UTC()),
		}
		if err := checkpoint.SaveCheckpoint(ctx, store.WorldEngine, cpKey, cp); err != nil {
			return nil, errors.Wrap(err, "kvm-qemu: save sandbox checkpoint")
		}
		inst.mtx.Lock()
		inst.parentCheckpointKey = cpKey
		inst.mtx.Unlock()
	}

	return &forge_sandbox.SnapshotResult{
		BackendID:      forge_sandbox.BackendKvmQemu,
		AbiVersion:     abiVersion,
		OverlayRootRef: overlayRef.MarshalString(),
		VmStateRef:     vmStateRef.MarshalString(),
		CheckpointKey:  cpKey,
	}, nil
}

// Restore enforces strict backend ABI checking (failing closed with
// ErrAbiMismatch unless DiskOnlyColdBoot is set), loads the SandboxCheckpoint
// from World, mounts a fresh CoW overlay branch without mutating the base
// checkpoint, and boots QEMU with optional QMP incoming RAM streaming.
func (r *Runtime) Restore(ctx context.Context, req *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	// Enforce the caller-supplied ABI fence before inspecting store state.
	if req != nil && !req.DiskOnlyColdBoot && req.ExpectedAbiVersion != "" && req.ExpectedAbiVersion != abiVersion {
		return nil, errors.Wrapf(forge_sandbox.ErrAbiMismatch, "checkpoint ABI %q != %q", req.ExpectedAbiVersion, abiVersion)
	}

	// Require a configured checkpoint store with WorldEngine and BucketTemplate.
	store := r.getCheckpointStore()
	if store == nil || store.WorldEngine == nil || store.BucketTemplate == nil {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "kvm-qemu checkpoint restore is not configured")
	}
	if req == nil || req.Start == nil || req.Start.Spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if strings.TrimSpace(req.CheckpointKey) == "" {
		return nil, errors.New("kvm-qemu: checkpoint key is required for restore")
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
	restorePlan, err := checkpoint.ValidateRestoreABI(cp, forge_sandbox.BackendKvmQemu, abiVersion, mode)
	if err != nil {
		return nil, err
	}

	// Resolve the VM RAM manifest before launching QEMU when full RAM restore applies.
	var blockStore block.StoreOps
	var ramManifest *checkpoint.VmStateManifest
	if restorePlan.RestoreRAM {
		blockStore = store.ResolvedBlockStore()
		if blockStore == nil {
			return nil, errors.New("kvm-qemu: block store is required to restore VM RAM state")
		}
		ramManifest = restorePlan.VmStateManifest
		if ramManifest == nil || len(ramManifest.GetChunks()) == 0 {
			ramManifest, err = checkpoint.LoadRAMManifest(ctx, blockStore, restorePlan.VmStateManifestRef)
			if err != nil {
				return nil, err
			}
		}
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

	// Launch QEMU using the restored overlay branch without mutating req.Start.
	startReq := *req.Start
	startReq.RootCursor = overlay.Cursor()
	startReq.UpperCursor = nil
	startRes, inst, err := r.startInstance(ctx, &startReq, overlay, req.CheckpointKey, restorePlan.RestoreRAM)
	if err != nil {
		overlay.Release()
		return nil, err
	}

	// Stream decompressed RAM chunks into QEMU via QMP migrate-incoming when
	// restoring full VM state, cleaning up the paused VM on failure.
	if restorePlan.RestoreRAM {
		if err := r.restoreQMPRAM(ctx, inst, blockStore, store.RAMChunkSize, ramManifest); err != nil {
			_, _ = r.Stop(context.WithoutCancel(ctx), startReq.RuntimeID)
			return nil, err
		}
	}
	return startRes, nil
}

// restoreQMPRAM dials the launched QEMU instance's QMP socket, streams the
// chunked RAM manifest through QMPSnapshotStream.Restore, and resumes the VM
// via QMP cont.
func (r *Runtime) restoreQMPRAM(
	ctx context.Context,
	inst *instance,
	blockStore block.StoreOps,
	chunkSize int,
	manifest *checkpoint.VmStateManifest,
) error {
	// Wait for QEMU to open qmp.sock and complete the QMP handshake.
	qmpClient, err := dialQMPUntilReady(ctx, inst.qmpSocket, inst.done)
	if err != nil {
		return errors.Wrap(err, "kvm-qemu: dial QMP for RAM restore")
	}
	defer qmpClient.Close()

	// Stream decompressed RAM chunks from Hydra into QEMU via migrate-incoming.
	migSock := filepath.Join(inst.runtimeDir, "mig-"+strconv.FormatUint(r.migSeq.Add(1), 10)+".sock")
	qmpStream := checkpoint.NewQMPSnapshotStream(blockStore, chunkSize)
	if _, err := qmpStream.Restore(ctx, manifest, migSock, func(egCtx context.Context, uri string) error {
		return qmpClient.MigrateIncoming(egCtx, uri)
	}); err != nil {
		return errors.Wrap(err, "kvm-qemu: stream QMP incoming RAM")
	}

	// Resume the restored VM now that incoming migration has completed.
	if err := qmpClient.Cont(ctx); err != nil {
		return errors.Wrap(err, "kvm-qemu: resume VM after RAM restore")
	}
	return nil
}

// dialQMPUntilReady dials qmpSocket, retrying briefly until QEMU creates the
// socket, the VM exits, or ctx is canceled.
func dialQMPUntilReady(ctx context.Context, qmpSocket string, done <-chan struct{}) (*QMPClient, error) {
	// Bound total QMP readiness wait while polling briefly for qmp.sock.
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Retry dialing QMP until QEMU creates qmp.sock, exits, or the deadline passes.
	//gostyle:timer deadline
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		client, err := DialQMP(dialCtx, qmpSocket)
		if err == nil {
			return client, nil
		}
		select {
		case <-done:
			return nil, errors.Wrap(err, "qemu exited before QMP became ready")
		case <-dialCtx.Done():
			return nil, errors.Wrap(err, "timed out waiting for QMP socket")
		case <-ticker.C:
		}
	}
}

// Reconcile discovers surviving QEMU processes from persisted
// BackendRuntimeIdentity across Worker daemon restarts, adopting live VMs for
// subsequent Stop calls or cleaning up dead state and emitting CleanupReceipt.
func (r *Runtime) Reconcile(
	ctx context.Context,
	identity *forge_runtime.BackendRuntimeIdentity,
) (*forge_sandbox.ReconcileResult, error) {
	// Require a kvm-qemu runtime identity.
	if identity == nil || identity.GetBackend() != forge_sandbox.BackendKvmQemu {
		return nil, errors.New("kvm-qemu: invalid runtime identity")
	}
	runtimeID := identity.GetId()

	// Find the VM among the tracked instances or in the process table.
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if !ok {
		recovered, err := r.loadPersistedInstance(runtimeID, stopEnvValue(identity.GetStopEnv(), envRuntimeDir))
		if err != nil {
			return nil, err
		}
		if recovered != nil {
			if secs := identity.GetStopTimeoutSeconds(); secs > 0 {
				recovered.stopTimeout = time.Duration(secs) * time.Second
			}
			inst = r.trackRecovered(recovered)
		}
	}
	if inst != nil && !inst.hasExited() {
		return &forge_sandbox.ReconcileResult{Running: true}, nil
	}

	// Release what the exited VM left behind, retaining serial.log.
	receipt, err := r.Stop(ctx, runtimeID)
	if err != nil {
		return nil, err
	}
	return &forge_sandbox.ReconcileResult{Cleanup: receipt}, nil
}

// CrashLog returns the end of the guest serial console log for runtimeID, even
// after abrupt SIGKILL termination and Stop cleanup.
func (r *Runtime) CrashLog(runtimeID string) ([]byte, error) {
	// Return the live serial ring buffer when the instance is still tracked.
	r.mtx.Lock()
	inst, hasInst := r.instances[runtimeID]
	logPath, hasLog := r.crashLogs[runtimeID]
	r.mtx.Unlock()
	if hasInst && inst.serialLog != nil {
		return inst.serialLog.Snapshot(), nil
	}

	// Fall back to the durable serial.log file retained on disk after Stop.
	if !hasLog {
		logPath = filepath.Join(r.baseDir, sanitizeName(runtimeID), "serial.log")
	}
	data, err := readFileTail(logPath, defaultSerialRingBytes)
	if err != nil {
		return nil, errors.Wrap(err, "kvm-qemu: read crash log")
	}
	return data, nil
}

// loadPersistedInstance reconstructs an instance that another daemon started from
// the process table and its files on disk. It returns nil when neither has a
// trace of it, and an error when the process table cannot be read, because the
// VM could then still be running.
func (r *Runtime) loadPersistedInstance(runtimeID, runtimeDir string) (*instance, error) {
	// Resolve the per-instance runtime directory and persisted file paths.
	if strings.TrimSpace(runtimeDir) == "" {
		runtimeDir = filepath.Join(r.baseDir, sanitizeName(runtimeID))
	}
	pidFile := filepath.Join(runtimeDir, "qemu.pid")
	qmpSocket := filepath.Join(runtimeDir, "qmp.sock")
	serialPath := filepath.Join(runtimeDir, "serial.log")

	// Find QEMU processes by verified owner record and argument vector, never
	// trusting a raw PID file alone.
	table, err := readProcessTable()
	if err != nil {
		return nil, errors.Wrap(err, "kvm-qemu: read process table")
	}
	seen := make(map[int]struct{})
	var adopted []adoptedProcess
	if rec, ok := readOwnerRecord(runtimeDir); ok {
		if outcome, verErr := verifyOwnerRecordProcess(rec, pidFile); verErr == nil && outcome == device_reclaim.OutcomeStillRunning {
			adopted = append(adopted, adoptedProcess{
				pid:            rec.PID,
				bootID:         rec.BootID,
				startTimeTicks: rec.StartTimeTicks,
				hasIdentity:    true,
			})
			seen[rec.PID] = struct{}{}
		}
	}

	// Merge any unrecorded QEMU processes matching this directory's pidfile.
	for _, p := range findQemu(table, pidFile) {
		if _, ok := seen[p.pid]; ok {
			continue
		}
		adopted = append(adopted, newAdoptedProcess(p.pid))
		seen[p.pid] = struct{}{}
	}
	_, pidErr := os.Stat(pidFile)
	_, qmpErr := os.Stat(qmpSocket)
	_, ownerErr := os.Stat(filepath.Join(runtimeDir, ownerRecordFile))
	if len(adopted) == 0 && pidErr != nil && qmpErr != nil && ownerErr != nil {
		return nil, nil
	}

	// Detect a persisted private D-Bus display socket for adopted VMs.
	dbusSock := filepath.Join(runtimeDir, "display-dbus.sock")
	dbusNode := ""
	vaapiBin := ""
	if _, err := os.Stat(dbusSock); err == nil {
		if node, bin, ok := detectDBusVAAPI(r.renderNode); ok {
			dbusNode = node
			vaapiBin = bin
		} else {
			dbusSock = ""
		}
	} else {
		dbusSock = ""
	}

	// Return an adopted instance handle referencing the live processes.
	return &instance{
		runtimeID:         runtimeID,
		runtimeDir:        runtimeDir,
		qmpSocket:         qmpSocket,
		pidFile:           pidFile,
		serialLog:         NewSerialLog(serialPath, defaultSerialRingBytes),
		stopTimeout:       defaultStopTimeout,
		dbusDisplaySocket: dbusSock,
		dbusRenderNode:    dbusNode,
		vaapiEncoderPath:  vaapiBin,
		adopted:           adopted,
		stopSem:           make(chan struct{}, 1),
	}, nil
}

// isStopped reports whether Stop has closed the instance.
func (i *instance) isStopped() bool {
	i.mtx.Lock()
	stopped := i.stopped
	i.mtx.Unlock()
	return stopped
}

// matchesAdopted verifies that proc still identifies the same QEMU process
// (command line, boot ID, and kernel start time) before reading liveness or
// delivering a signal.
func (i *instance) matchesAdopted(proc adoptedProcess) bool {
	// Verify the command line carries this instance's -pidfile argument.
	if !hasPIDFile(processCommand(proc.pid), i.pidFile) {
		return false
	}
	if !proc.hasIdentity {
		return true
	}

	// Verify the host boot ID and kernel start time still match the snapshot.
	bootID, err := device_reclaim.CurrentBootID()
	if err != nil || bootID != proc.bootID {
		return false
	}
	startTime, err := device_reclaim.ProcessStartTime(proc.pid)
	return err == nil && startTime == proc.startTimeTicks
}

// signal delivers sig to every QEMU process group of the instance. It verifies
// each adopted PID against its command line, boot ID, and kernel start time
// first, because the host reuses PIDs.
func (i *instance) signal(sig syscall.Signal) {
	if i.qemu != nil {
		if !i.hasExited() {
			_ = signalProcessGroup(i.qemu.cmd.Process.Pid, sig)
		}
		return
	}
	for _, proc := range i.adopted {
		if i.matchesAdopted(proc) {
			_ = signalProcessGroup(proc.pid, sig)
		}
	}
}

// hasExited reports whether every QEMU process of the instance has terminated.
func (i *instance) hasExited() bool {
	if i.done != nil {
		select {
		case <-i.done:
			return true
		default:
			return false
		}
	}
	return !slices.ContainsFunc(i.adopted, i.matchesAdopted)
}

// waitExit waits up to d (or until ctx cancels) for the QEMU process to exit.
func (i *instance) waitExit(ctx context.Context, d time.Duration) bool {
	// Return immediately if the process has already exited.
	if i.hasExited() {
		return true
	}

	// Wait on the tracked child completion channel up to d when available.
	//gostyle:timer deadline
	timer := time.NewTimer(d)
	defer timer.Stop()
	if i.done != nil {
		select {
		case <-i.done:
			return true
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		}
	}

	// Poll an adopted QEMU, which is not this process's child to wait for.
	//gostyle:timer deadline
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if i.hasExited() {
				return true
			}
		case <-timer.C:
			return i.hasExited()
		case <-ctx.Done():
			return i.hasExited()
		}
	}
}

// getOrDialBridge returns the instance's live GuestBridge client, dialing one
// when none was dialed yet or the last one's connection ended. It returns
// ErrRuntimeNotFound once Stop closed the client.
func (i *instance) getOrDialBridge(ctx context.Context) (*guestbridge_host.Client, error) {
	// Reuse the live client and refuse to dial once stopped.
	i.mtx.Lock()
	client, addr, stopped := i.bridgeClient, i.bridgeAddr, i.stopped
	i.mtx.Unlock()
	if stopped || addr == nil {
		return nil, errors.Wrap(forge_sandbox.ErrRuntimeNotFound, "kvm-qemu runtime stopped")
	}
	if client != nil && !client.Closed() {
		return client, nil
	}

	// Dial outside the lock, then keep whichever live client was stored first,
	// or none when Stop ran meanwhile.
	dialed, err := guestbridge_host.Dial(ctx, addr)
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
		return nil, errors.Wrap(forge_sandbox.ErrRuntimeNotFound, "kvm-qemu runtime stopped")
	}
	return client, nil
}

// cleanupRuntimeSockets removes transient sockets and pidfiles while retaining
// serial.log for post-mortem crash inspection.
func cleanupRuntimeSockets(runtimeDir, qmpSocket, pidFile string) {
	if qmpSocket != "" {
		_ = os.Remove(qmpSocket)
	}
	if pidFile != "" {
		_ = os.Remove(pidFile)
	}
	if runtimeDir != "" {
		_ = os.Remove(filepath.Join(runtimeDir, ownerRecordFile))
		_ = os.Remove(filepath.Join(runtimeDir, "plan9.sock"))
		_ = os.Remove(filepath.Join(runtimeDir, "s4fs.sock"))
		_ = os.Remove(filepath.Join(runtimeDir, "display-dbus.sock"))
		_ = os.Remove(filepath.Join(runtimeDir, "dbus.conf"))
	}
}

// stopEnvValue reads key from KEY=VALUE entries in StopEnv.
func stopEnvValue(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if val, ok := strings.CutPrefix(entry, prefix); ok {
			return val
		}
	}
	return ""
}

// _ is a type assertion.
var (
	_ forge_sandbox.SandboxRuntime = (*Runtime)(nil)
	_ forge_sandbox.OrphanReaper   = (*Runtime)(nil)
	_ forge_sandbox.AllStopper     = (*Runtime)(nil)
)
