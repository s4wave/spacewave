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
	"syscall"
	"time"

	"github.com/pkg/errors"
	display_virtual "github.com/s4wave/spacewave/core/display/virtual"
	"github.com/s4wave/spacewave/core/frametrack"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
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
	// bridgeAddr is the persistent GuestBridge endpoint (vsock or Unix socket).
	bridgeAddr *guestbridge.Address
	// stopTimeout bounds graceful QMP/SIGTERM shutdown before SIGKILL.
	stopTimeout time.Duration
	// gpuCardReserved records whether a GPU card was reserved for VAAPI encode.
	gpuCardReserved bool
	// cmd is non-nil for QEMU processes spawned by this Runtime process.
	cmd *exec.Cmd
	// adoptedPID is set when Reconcile adopts a surviving QEMU after restart.
	adoptedPID int
	// done closes once cmd.Wait returns (nil for adopted instances).
	done chan struct{}

	// mtx guards exitCode, waitErr, and bridgeClient.
	mtx sync.Mutex
	// exitCode records the QEMU process exit code after exit.
	exitCode int
	// waitErr records any non-ExitError wait failure.
	waitErr error
	// bridgeClient caches the single persistent muxed GuestBridge client.
	bridgeClient *guestbridge_host.Client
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

	// mtx guards instances and crashLogs.
	mtx sync.Mutex
	// instances maps runtime IDs to running or adopted VM instances.
	instances map[string]*instance
	// crashLogs retains serial log paths after Stop so crash logs remain
	// readable even after force-kill and capacity release.
	crashLogs map[string]string
}

// NewRuntime constructs a kvm-qemu SandboxRuntime storing per-instance QMP,
// pidfile, and serial log state under baseDir.
func NewRuntime(baseDir string, consent forge_sandbox.PolicyConsent, probe HostProbeFunc) *Runtime {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Join(os.TempDir(), "spacewave-kvm-qemu")
	}
	if probe == nil {
		probe = DetectHostCapabilities
	}
	return &Runtime{
		baseDir:   baseDir,
		consent:   consent,
		probeHost: probe,
		instances: make(map[string]*instance),
		crashLogs: make(map[string]string),
	}
}

// Capabilities advertises the kvm-qemu backend, ISOLATION_FLOOR_NATIVE_KVM,
// supported network modes, and snapshot/restore capability.
func (r *Runtime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	hostCaps := r.probeHost()
	return &forge_sandbox.BackendCapabilities{
		BackendId:               forge_sandbox.BackendKvmQemu,
		IsolationFloor:          forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		SupportsGuiWayland:      true,
		SupportsSnapshotRestore: true,
		SupportsKvmNested:       hostCaps.NestedKVM,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST,
		},
		AbiVersion: abiVersion,
	}, nil
}

// Start validates the spec, checks DevicePolicy consent and desktop host lock,
// starts any plan9fs bridge, launches QEMU in its own process group with QMP,
// pidfile, and serial crash log capture, and returns its persisted
// BackendRuntimeIdentity.
func (r *Runtime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Validate capabilities, local DevicePolicy consent, and host KVM readiness.
	if req == nil || req.Spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if strings.TrimSpace(req.RuntimeID) == "" {
		return nil, errors.New("kvm-qemu: runtime id is required")
	}
	caps, err := r.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if err := forge_sandbox.ValidateBackendCapabilities(req.Spec, caps); err != nil {
		return nil, err
	}
	if r.consent != nil {
		if err := r.consent.CheckConsent(ctx, req.SpaceID, forge_sandbox.BackendKvmQemu, req.Spec); err != nil {
			return nil, err
		}
	}

	// Build the deterministic launch plan and create the per-instance directory.
	hostCaps := r.probeHost()
	runtimeDir, err := ensureRuntimeDir(r.baseDir, req.RuntimeID)
	if err != nil {
		return nil, err
	}
	plan, err := BuildLaunchPlan(req, runtimeDir, hostCaps)
	if err != nil {
		return nil, err
	}

	// Start the db/unixfs/plan9fs Unix socket server when booting a stock kernel
	// with a UnixFS/OCI RootCursor.
	var p9 *Plan9Bridge
	if plan.MountTransport == MountTransportPlan9FS && req.RootCursor != nil {
		p9, err = StartPlan9Bridge(ctx, plan.Plan9SocketPath, req.RootCursor, req.UpperCursor)
		if err != nil {
			return nil, err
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

	// Spawn QEMU in its own process group and close plan9fs on launch failure.
	if err := cmd.Start(); err != nil {
		_ = p9.Close()
		return nil, errors.Wrap(err, "kvm-qemu: start qemu process")
	}

	// Persist the child PID immediately and register the live instance for
	// Stop, Attach, and Reconcile.
	_ = os.WriteFile(plan.PIDFilePath, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600)
	stopTimeout := defaultStopTimeout
	if secs := req.Spec.GetStopTimeoutSeconds(); secs > 0 {
		stopTimeout = time.Duration(secs) * time.Second
	}
	inst := &instance{
		runtimeID:       req.RuntimeID,
		reservationKey:  req.ReservationObjectKey,
		executionKey:    req.ExecutionObjectKey,
		generation:      req.Generation,
		runtimeDir:      plan.RuntimeDir,
		qmpSocket:       plan.QMPSocketPath,
		pidFile:         plan.PIDFilePath,
		serialLog:       serialLog,
		plan9:           p9,
		bridgeAddr:      plan.GuestBridgeAddr,
		stopTimeout:     stopTimeout,
		gpuCardReserved: req.Spec.GetCapabilities().GetGpuCards().GetCount() > 0,
		cmd:             cmd,
		done:            make(chan struct{}),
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
	}, nil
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

	// Close GuestBridge and plan9fs mounts and clean up sockets/pidfile while
	// keeping serial.log intact for crash log inspection.
	inst.mtx.Lock()
	bc := inst.bridgeClient
	inst.bridgeClient = nil
	inst.mtx.Unlock()
	if bc != nil {
		_ = bc.Close()
	}
	if inst.plan9 != nil {
		_ = inst.plan9.Close()
	}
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

// Attach opens a live terminal or headless Wayland virtual display session over
// the instance's single persistent muxed GuestBridge connection (virtio-vsock
// or private Unix socket).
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
	if inst.bridgeAddr == nil {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "kvm-qemu instance has no GuestBridge address")
	}

	// Reuse or dial the instance's single persistent muxed GuestBridge client.
	client, err := inst.getOrDialBridge(ctx)
	if err != nil {
		return nil, err
	}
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

// Snapshot reports that live QMP memory and overlay snapshots are not yet
// configured on this runtime.
func (r *Runtime) Snapshot(_ context.Context, _ string) (*forge_sandbox.SnapshotResult, error) {
	return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "kvm-qemu snapshots are not configured")
}

// Restore enforces strict backend ABI checking (failing closed with
// ErrAbiMismatch) and otherwise reports that checkpoint restore is not yet
// configured.
func (r *Runtime) Restore(_ context.Context, req *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	if req != nil && req.ExpectedAbiVersion != "" && req.ExpectedAbiVersion != abiVersion {
		return nil, errors.Wrapf(forge_sandbox.ErrAbiMismatch, "checkpoint ABI %q != %q", req.ExpectedAbiVersion, abiVersion)
	}
	return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "kvm-qemu checkpoint restore is not configured")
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

	// Return an adopted instance handle referencing the persisted files.
	return &instance{
		runtimeID:   runtimeID,
		runtimeDir:  runtimeDir,
		qmpSocket:   qmpSocket,
		pidFile:     pidFile,
		serialLog:   NewSerialLog(serialPath, defaultSerialRingBytes),
		stopTimeout: defaultStopTimeout,
		adoptedPID:  pid,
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

// getOrDialBridge returns the cached persistent muxed GuestBridge client or
// dials it once.
func (i *instance) getOrDialBridge(ctx context.Context) (*guestbridge_host.Client, error) {
	// Return the cached persistent GuestBridge client when already open.
	i.mtx.Lock()
	if i.bridgeClient != nil {
		client := i.bridgeClient
		i.mtx.Unlock()
		return client, nil
	}
	i.mtx.Unlock()

	// Dial GuestBridge outside the lock and store the winner if raced.
	client, err := guestbridge_host.Dial(ctx, i.bridgeAddr)
	if err != nil {
		return nil, err
	}
	i.mtx.Lock()
	if i.bridgeClient == nil {
		i.bridgeClient = client
	} else {
		_ = client.Close()
		client = i.bridgeClient
	}
	i.mtx.Unlock()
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
		_ = os.Remove(filepath.Join(runtimeDir, "plan9.sock"))
		_ = os.Remove(filepath.Join(runtimeDir, "s4fs.sock"))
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
