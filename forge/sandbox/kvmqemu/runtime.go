package sandbox_kvmqemu

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	display_virtual "github.com/s4wave/spacewave/core/display/virtual"
	"github.com/s4wave/spacewave/core/frametrack"
	"github.com/s4wave/spacewave/db/block"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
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
	// bridgeAddr is the persistent GuestBridge endpoint (vsock or Unix socket).
	bridgeAddr *guestbridge.Address
	// stopTimeout bounds graceful QMP/SIGTERM shutdown before SIGKILL.
	stopTimeout time.Duration
	// gpuCardReserved records whether a GPU card was reserved for VAAPI encode.
	gpuCardReserved bool
	// dbusDaemon is the per-sandbox private dbus-daemon for -display dbus.
	dbusDaemon *exec.Cmd
	// dbusDisplaySocket is the private Unix socket for QEMU Display1 D-Bus.
	dbusDisplaySocket string
	// dbusRenderNode is the host DRM render node used by spacewave-vaapi-encoder.
	dbusRenderNode string
	// vaapiEncoderPath is the resolved spacewave-vaapi-encoder helper binary.
	vaapiEncoderPath string
	// cmd is non-nil for QEMU processes spawned by this Runtime process.
	cmd *exec.Cmd
	// adoptedPID is set when Reconcile adopts a surviving QEMU after restart.
	adoptedPID int
	// done closes once cmd.Wait returns (nil for adopted instances).
	done chan struct{}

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

// Config configures a kvm-qemu SandboxRuntime, including optional Hydra/World
// checkpoint storage for live QMP RAM and O(1) overlay Snapshot/Restore.
type Config struct {
	// BaseDir holds per-instance runtime directories (qmp.sock, qemu.pid, serial.log).
	BaseDir string
	// Consent checks local DevicePolicy before starting a VM.
	Consent forge_sandbox.PolicyConsent
	// ProbeHost probes KVM, QEMU, nested KVM, and desktop host lock state.
	ProbeHost HostProbeFunc
	// CheckpointStore enables live QMP RAM and O(1) overlay Snapshot/Restore.
	CheckpointStore *checkpoint.Store
}

// Runtime implements forge_sandbox.SandboxRuntime for Linux QEMU + KVM virtual
// machines booting Spacewave OS (s4fs-kmod) or stock Linux kernels (plan9fs).
type Runtime struct {
	// baseDir holds per-instance runtime directories (qmp.sock, qemu.pid, serial.log).
	baseDir string
	// consent checks local DevicePolicy before starting a VM.
	consent forge_sandbox.PolicyConsent
	// probeHost probes KVM, QEMU, nested KVM, and desktop host lock state.
	probeHost HostProbeFunc
	// migSeq allocates short, collision-free Unix migration socket names.
	migSeq atomic.Uint64

	// mtx guards checkpointStore, instances, and crashLogs.
	mtx sync.Mutex
	// checkpointStore holds optional Hydra/World handles for Snapshot/Restore.
	checkpointStore *checkpoint.Store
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
		baseDir:         baseDir,
		consent:         cfg.Consent,
		probeHost:       probe,
		checkpointStore: cfg.CheckpointStore,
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
// supported network modes, and snapshot/restore capability.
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
			forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST,
			forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET,
		},
		AbiVersion: abiVersion,
	}, nil
}

// CheckHost returns ErrBackendUnavailable when spec needs KVM and /dev/kvm is
// not read-write for this process or QEMU is missing, and ErrPolicyDenied while
// a desktop host lock is active. Selection then skips this host so a capable
// Worker in the Space claims the sandbox. Costs one host probe.
func (r *Runtime) CheckHost(_ context.Context, spec *forge_sandbox.SandboxSpec) error {
	// Refuse while locked, without QEMU, or without KVM when spec needs it.
	hostCaps := r.probeHost()
	if hostCaps.DesktopLocked {
		return errors.Wrapf(forge_sandbox.ErrPolicyDenied, "desktop host lock active: %s", hostCaps.DesktopLockReason)
	}
	cfg := spec.GetKvmQemu()
	if strings.TrimSpace(cfg.GetQemuPath()) == "" && hostCaps.QemuPath == "" {
		return errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "kvm-qemu requires %s", defaultQemuBinary)
	}
	accel := strings.TrimSpace(cfg.GetAccel())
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
// restored CoW overlay branch and -incoming defer for live RAM migration.
func (r *Runtime) startInstance(
	ctx context.Context,
	req *forge_sandbox.StartRequest,
	restoredOverlay *checkpoint.OverlayCheckpoint,
	parentCheckpointKey string,
	incomingDefer bool,
) (*forge_sandbox.StartResult, *instance, error) {
	// Validate capabilities, local DevicePolicy consent, and host KVM readiness.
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

	// Build the deterministic launch plan and create the per-instance directory.
	hostCaps := r.probeHost()
	runtimeDir, err := ensureRuntimeDir(r.baseDir, req.RuntimeID)
	if err != nil {
		return nil, nil, err
	}
	plan, err := BuildLaunchPlan(req, runtimeDir, hostCaps)
	if err != nil {
		return nil, nil, err
	}
	if incomingDefer {
		plan.Args = append(plan.Args, "-incoming", "defer")
	}

	// Attach a Hydra CoW OverlayCheckpoint when a bucket template is configured
	// and the caller did not supply a restored overlay or explicit upper cursor.
	store := r.getCheckpointStore()
	overlay := restoredOverlay
	ownedOverlay := false
	if overlay == nil && store != nil && store.BucketTemplate != nil && req.UpperCursor == nil {
		overlay, err = checkpoint.NewOverlayCheckpoint(context.WithoutCancel(ctx), req.RootCursor, store.BucketTemplate)
		if err != nil {
			return nil, nil, err
		}
		ownedOverlay = true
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
				if ownedOverlay {
					overlay.Release()
				}
				return nil, nil, err
			}
		}
	}

	// Start the per-sandbox private dbus-daemon before QEMU when zero-copy
	// D-Bus DMA-BUF display capture is enabled.
	var dbusCmd *exec.Cmd
	if plan.DBusDisplaySocket != "" {
		dbusCmd, err = startPrivateDBusDaemon(plan.RuntimeDir, plan.DBusDisplaySocket)
		if err != nil {
			_ = p9.Close()
			if ownedOverlay {
				overlay.Release()
			}
			return nil, nil, err
		}
	}

	// Create the QEMU command with process-group isolation and serial ring capture.
	serialLog := NewSerialLog(plan.SerialLogPath, defaultSerialRingBytes)
	cmd := exec.Command(plan.QemuPath, plan.Args...) //nolint:gosec // QEMU path and argv validated by BuildLaunchPlan
	configureProcessGroup(cmd)

	// Tee QEMU stdout and stderr into the serial ring log and caller streams.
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

	// Spawn QEMU in its own process group and close plan9fs and dbus-daemon on launch failure.
	if err := cmd.Start(); err != nil {
		stopDBusDaemon(dbusCmd)
		_ = p9.Close()
		if ownedOverlay {
			overlay.Release()
		}
		return nil, nil, errors.Wrap(err, "kvm-qemu: start qemu process")
	}

	// Persist the child PID immediately and register the live instance for
	// Stop, Attach, Snapshot, and Reconcile.
	_ = os.WriteFile(plan.PIDFilePath, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600)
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
		bridgeAddr:          plan.GuestBridgeAddr,
		stopTimeout:         stopTimeout,
		gpuCardReserved:     req.Spec.GetCapabilities().GetGpuCards().GetCount() > 0,
		dbusDaemon:          dbusCmd,
		dbusDisplaySocket:   plan.DBusDisplaySocket,
		dbusRenderNode:      plan.DBusRenderNode,
		vaapiEncoderPath:    plan.VAAPIEncoderPath,
		cmd:                 cmd,
		done:                make(chan struct{}),
		parentCheckpointKey: parentCheckpointKey,
	}
	r.mtx.Lock()
	r.instances[req.RuntimeID] = inst
	r.crashLogs[req.RuntimeID] = plan.SerialLogPath
	r.mtx.Unlock()

	// Monitor QEMU exit in the background so Wait and Stop observe termination
	// immediately and retain crash logs even after SIGKILL.
	go func() {
		// Wait for QEMU to terminate and extract its numeric exit code.
		waitErr := cmd.Wait()
		exitCode := 0
		var recordedErr error
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else {
				exitCode = -1
				recordedErr = waitErr
			}
		}

		// Record the terminal exit state and wake every waiter.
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

// Stop attempts graceful QMP system_powerdown and quit, escalates to SIGTERM
// and SIGKILL on deadline, waits for confirmed process exit and socket/mount
// cleanup, retains instance tracking on failure, and emits CleanupReceipt with
// RuntimeStopped=true only after teardown completes.
func (r *Runtime) Stop(ctx context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Look up the tracked instance or recover a persisted runtime from baseDir.
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if !ok {
		recovered, found := r.loadPersistedInstance(runtimeID, "")
		if !found {
			return &forge_runtime.CleanupReceipt{
				RuntimeIdentity: runtimeID,
				RuntimeStopped:  true,
				Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
			}, nil
		}
		inst = recovered
		r.mtx.Lock()
		r.instances[runtimeID] = inst
		r.mtx.Unlock()
	}

	// Terminate the QEMU process via QMP first, escalating to SIGTERM/SIGKILL.
	if err := r.stopInstanceProcess(ctx, inst); err != nil {
		return &forge_runtime.CleanupReceipt{
			ReservationObjectKey: inst.reservationKey,
			ExecutionObjectKey:   inst.executionKey,
			RuntimeIdentity:      runtimeID,
			Generation:           inst.generation,
			RuntimeStopped:       false,
			Reason:               forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		}, err
	}

	// Close GuestBridge and plan9fs mounts before tearing down overlays and sockets.
	inst.mtx.Lock()
	bc := inst.bridgeClient
	inst.bridgeClient = nil
	inst.stopped = true
	inst.mtx.Unlock()
	if bc != nil {
		_ = bc.Close()
	}
	if inst.plan9 != nil {
		_ = inst.plan9.Close()
	}

	// Release CoW overlays, stop the private dbus-daemon, and remove transient
	// sockets while keeping serial.log intact for crash inspection.
	if inst.overlay != nil {
		inst.overlay.Release()
	}
	stopDBusDaemon(inst.dbusDaemon)
	inst.dbusDaemon = nil
	cleanupRuntimeSockets(inst.runtimeDir, inst.qmpSocket, inst.pidFile)

	// Confirm the process is gone before clearing tracking and emitting receipt.
	r.mtx.Lock()
	delete(r.instances, runtimeID)
	if inst.serialLog != nil && inst.serialLog.filePath != "" {
		r.crashLogs[runtimeID] = inst.serialLog.filePath
	}
	r.mtx.Unlock()
	return &forge_runtime.CleanupReceipt{
		ReservationObjectKey: inst.reservationKey,
		ExecutionObjectKey:   inst.executionKey,
		RuntimeIdentity:      runtimeID,
		Generation:           inst.generation,
		RuntimeStopped:       true,
		Reason:               forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
	}, nil
}

// stopInstanceProcess orchestrates QMP graceful shutdown -> SIGTERM -> SIGKILL
// and waits for confirmed process exit.
func (r *Runtime) stopInstanceProcess(ctx context.Context, inst *instance) error {
	// Return immediately if the tracked process has already exited.
	if inst.hasExited() {
		return nil
	}

	// Step 1: Attempt graceful QMP system_powerdown and quit.
	grace := inst.stopTimeout
	if grace <= 0 {
		grace = defaultStopTimeout
	}
	qmpGrace := max(min(grace/2, 2*time.Second), 150*time.Millisecond)
	if inst.qmpSocket != "" {
		qmpCtx, cancelQMP := context.WithTimeout(ctx, qmpGrace)
		if client, err := DialQMP(qmpCtx, inst.qmpSocket); err == nil {
			_ = client.SystemPowerdown(qmpCtx)
			if !inst.waitExit(ctx, qmpGrace/2) {
				_ = client.Quit(qmpCtx)
				inst.waitExit(ctx, qmpGrace/2)
			}
			_ = client.Close()
		}
		cancelQMP()
		if inst.hasExited() {
			return nil
		}
	}

	// Step 2: Escalate to SIGTERM on the QEMU process group.
	pid := inst.pid()
	if pid > 0 {
		_ = signalProcessGroup(pid, syscall.SIGTERM)
		termGrace := max(min(grace/2, 2*time.Second), 150*time.Millisecond)
		if inst.waitExit(ctx, termGrace) {
			return nil
		}

		// Step 3: Force-kill with SIGKILL and wait for confirmed exit.
		_ = signalProcessGroup(pid, syscall.SIGKILL)
		if inst.waitExit(ctx, 2*time.Second) {
			return nil
		}
	}
	if inst.hasExited() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Errorf("kvm-qemu: process %d did not exit after SIGKILL", pid)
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

	// Prefer host-side zero-copy QEMU D-Bus DMA-BUF -> VA-API display capture
	// and direct D-Bus input whenever this VM was launched with -display dbus.
	if attachment.GetKind() == forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY &&
		inst.dbusDisplaySocket != "" && inst.vaapiEncoderPath != "" {
		return openDBusDisplayAttachment(ctx, inst.dbusDisplaySocket, inst.dbusRenderNode, inst.vaapiEncoderPath)
	}

	// Require a GuestBridge address for terminal or fallback display attachments.
	if inst.bridgeAddr == nil {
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

	// Check in-memory tracked instances first.
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if ok {
		if !inst.hasExited() {
			return &forge_sandbox.ReconcileResult{Running: true}, nil
		}
		cleanupRuntimeSockets(inst.runtimeDir, inst.qmpSocket, inst.pidFile)
		r.mtx.Lock()
		delete(r.instances, runtimeID)
		r.mtx.Unlock()
		return &forge_sandbox.ReconcileResult{
			Running: false,
			Cleanup: &forge_runtime.CleanupReceipt{
				RuntimeIdentity: runtimeID,
				RuntimeStopped:  true,
				Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
			},
		}, nil
	}

	// Inspect persisted runtime directory and pidfile from BackendRuntimeIdentity.
	runtimeDir := stopEnvValue(identity.GetStopEnv(), envRuntimeDir)
	persisted, found := r.loadPersistedInstance(runtimeID, runtimeDir)
	if !found {
		return &forge_sandbox.ReconcileResult{
			Running: false,
			Cleanup: &forge_runtime.CleanupReceipt{
				RuntimeIdentity: runtimeID,
				RuntimeStopped:  true,
				Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
			},
		}, nil
	}

	// Probe process liveness via PID and optional QMP query-status.
	alive := processAlive(persisted.adoptedPID)
	if !alive && persisted.qmpSocket != "" {
		qmpCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		if client, err := DialQMP(qmpCtx, persisted.qmpSocket); err == nil {
			_, _, statusErr := client.QueryStatus(qmpCtx)
			_ = client.Close()
			if statusErr == nil {
				alive = true
			}
		}
		cancel()
	}
	if alive {
		if secs := identity.GetStopTimeoutSeconds(); secs > 0 {
			persisted.stopTimeout = time.Duration(secs) * time.Second
		}
		r.mtx.Lock()
		r.instances[runtimeID] = persisted
		r.crashLogs[runtimeID] = persisted.serialLog.filePath
		r.mtx.Unlock()
		return &forge_sandbox.ReconcileResult{Running: true}, nil
	}

	// The persisted QEMU process is dead; clean up stale sockets/pidfile while
	// retaining serial.log and emit CleanupReceipt.
	cleanupRuntimeSockets(persisted.runtimeDir, persisted.qmpSocket, persisted.pidFile)
	r.mtx.Lock()
	r.crashLogs[runtimeID] = persisted.serialLog.filePath
	r.mtx.Unlock()
	return &forge_sandbox.ReconcileResult{
		Running: false,
		Cleanup: &forge_runtime.CleanupReceipt{
			RuntimeIdentity: runtimeID,
			RuntimeStopped:  true,
			Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		},
	}, nil
}

// CrashLog returns the retained guest serial console log for runtimeID, even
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
	data, err := os.ReadFile(logPath)
	if err != nil {
		return nil, errors.Wrap(err, "kvm-qemu: read crash log")
	}
	return data, nil
}

// loadPersistedInstance reconstructs an adopted instance from disk when a
// Worker restarts while a QEMU process is still running.
func (r *Runtime) loadPersistedInstance(runtimeID, runtimeDir string) (*instance, bool) {
	// Resolve the per-instance runtime directory and persisted file paths.
	if strings.TrimSpace(runtimeDir) == "" {
		runtimeDir = filepath.Join(r.baseDir, sanitizeName(runtimeID))
	}
	pidFile := filepath.Join(runtimeDir, "qemu.pid")
	qmpSocket := filepath.Join(runtimeDir, "qmp.sock")
	serialPath := filepath.Join(runtimeDir, "serial.log")

	// Require either a valid pidfile or an existing QMP socket to adopt.
	pid, hasPID := readPIDFile(pidFile)
	_, qmpErr := os.Stat(qmpSocket)
	if !hasPID && qmpErr != nil {
		return nil, false
	}

	// Detect a persisted private D-Bus display socket for adopted VMs.
	dbusSock := filepath.Join(runtimeDir, "display-dbus.sock")
	dbusNode := ""
	vaapiBin := ""
	if _, err := os.Stat(dbusSock); err == nil {
		if node, bin, ok := detectDBusVAAPI(); ok {
			dbusNode = node
			vaapiBin = bin
		} else {
			dbusSock = ""
		}
	} else {
		dbusSock = ""
	}

	// Return an adopted instance handle referencing the persisted files.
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
		adoptedPID:        pid,
	}, true
}

// pid returns the live OS PID for a spawned or adopted QEMU process.
func (i *instance) pid() int {
	// Prefer the tracked child process PID, then adopted PID, then pidfile.
	if i.cmd != nil && i.cmd.Process != nil {
		return i.cmd.Process.Pid
	}
	if i.adoptedPID > 0 {
		return i.adoptedPID
	}
	if pid, ok := readPIDFile(i.pidFile); ok {
		return pid
	}
	return 0
}

// hasExited reports whether the QEMU process has already terminated.
func (i *instance) hasExited() bool {
	if i.done != nil {
		select {
		case <-i.done:
			return true
		default:
			return false
		}
	}
	return !processAlive(i.pid())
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

	// Poll process liveness for an adopted QEMU PID after a Worker restart.
	//gostyle:timer deadline
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if !processAlive(i.pid()) {
				return true
			}
		case <-timer.C:
			return !processAlive(i.pid())
		case <-ctx.Done():
			return !processAlive(i.pid())
		}
	}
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
		return nil, errors.Wrap(forge_sandbox.ErrRuntimeNotFound, "kvm-qemu runtime stopped")
	}
	if client != nil && !client.Closed() {
		return client, nil
	}

	// Dial outside the lock, then keep whichever live client was stored first,
	// or none when Stop ran meanwhile.
	dialed, err := guestbridge_host.Dial(ctx, i.bridgeAddr)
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

// stopDBusDaemon terminates the per-sandbox private dbus-daemon process group.
func stopDBusDaemon(cmd *exec.Cmd) {
	// Send SIGTERM first and escalate to SIGKILL if dbus-daemon does not exit.
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = signalProcessGroup(cmd.Process.Pid, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		_ = signalProcessGroup(cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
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
var _ forge_sandbox.SandboxRuntime = (*Runtime)(nil)
