// Package sandbox_bwrap implements the Bubblewrap (bwrap) SandboxRuntime
// adapter for process-level Linux confinement under Forge admission.
package sandbox_bwrap

import (
	"bytes"
	"context"
	stderrors "errors"
	"maps"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/errors"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// abiVersion identifies the checkpoint ABI version of the bwrap adapter.
const abiVersion = "bwrap-v1"

// defaultStopTimeout is the grace period between SIGTERM and SIGKILL.
const defaultStopTimeout = 5 * time.Second

// instance tracks one running bwrap process and its completion state.
type instance struct {
	// cmd is the live bwrap subprocess.
	cmd *exec.Cmd
	// reservationKey is the Forge Reservation object key backing this run.
	reservationKey string
	// executionKey is the Execution holder key backing this run.
	executionKey string
	// generation is the fenced Reservation generation.
	generation uint64
	// stopTimeout is the SIGTERM grace period before SIGKILL.
	stopTimeout time.Duration
	// done closes after cmd.Wait completes and output is finalized.
	done chan struct{}
	// mtx guards exitCode, output, and waitErr.
	mtx sync.Mutex
	// exitCode is the process exit status once done closes.
	exitCode int
	// output holds combined stdout and stderr when no writers were supplied.
	output string
	// waitErr holds the error returned by cmd.Wait.
	waitErr error
}

// Runtime implements forge_sandbox.SandboxRuntime using Linux bubblewrap.
type Runtime struct {
	// bwrapPath is the default bwrap executable path.
	bwrapPath string
	// consent checks local DevicePolicy before starting a sandbox.
	consent forge_sandbox.PolicyConsent

	// mtx guards instances and starting.
	mtx sync.Mutex
	// starting holds the runtime IDs of launches in progress.
	starting map[string]struct{}
	// instances maps runtime IDs to running bwrap instances.
	instances map[string]*instance
}

// NewRuntime constructs a Bubblewrap SandboxRuntime adapter.
func NewRuntime(bwrapPath string, consent forge_sandbox.PolicyConsent) *Runtime {
	if strings.TrimSpace(bwrapPath) == "" {
		bwrapPath = "bwrap"
	}
	return &Runtime{
		bwrapPath: bwrapPath,
		consent:   consent,
		starting:  make(map[string]struct{}),
		instances: make(map[string]*instance),
	}
}

// Capabilities advertises the isolation floor and network modes enforced by
// the bwrap adapter.
func (r *Runtime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      forge_sandbox.BackendBwrap,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		},
		AbiVersion: abiVersion,
	}, nil
}

// CheckHost returns ErrBackendUnavailable when this host cannot run bwrap:
// not Linux, or the bwrap executable spec selects is not on PATH. Selection
// then skips this host so a capable Worker in the Space claims the sandbox.
func (r *Runtime) CheckHost(_ context.Context, spec *forge_sandbox.SandboxSpec) error {
	// Require Linux and the selected bwrap executable.
	if runtime.GOOS != "linux" {
		return errors.Wrap(forge_sandbox.ErrBackendUnavailable, "bwrap requires Linux")
	}
	binPath := r.bwrapPath
	if p := strings.TrimSpace(spec.GetBwrap().GetBwrapPath()); p != "" {
		binPath = p
	}
	if _, err := exec.LookPath(binPath); err != nil {
		return errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "bwrap executable %q not found: %v", binPath, err)
	}
	return nil
}

// Start validates the spec, checks DevicePolicy consent, launches bwrap with
// isolated namespaces and explicit mounts/environment, and returns its runtime
// identity and completion waiter.
func (r *Runtime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Validate the start request, capabilities, and local DevicePolicy consent.
	if req == nil || req.Spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if strings.TrimSpace(req.RuntimeID) == "" {
		return nil, errors.New("bwrap: runtime id is required")
	}
	caps, err := r.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if err := forge_sandbox.ValidateBackendCapabilities(req.Spec, caps); err != nil {
		return nil, err
	}
	if r.consent != nil {
		if err := r.consent.CheckConsent(ctx, req.SpaceID, forge_sandbox.BackendBwrap, req.Spec); err != nil {
			return nil, err
		}
	}
	if runtime.GOOS != "linux" {
		return nil, errors.Wrap(forge_sandbox.ErrBackendUnavailable, "bwrap requires Linux")
	}

	// Build the bwrap command line, applying any Worker-staged Space socket.
	mountedSpec := req.MountedSpec()
	if sockPath := strings.TrimSpace(req.SpaceSocketPath); sockPath != "" {
		mountedSpec = mountedSpec.CloneVT()
		bcfg := mountedSpec.GetBwrap().CloneVT()
		if bcfg == nil {
			bcfg = &forge_sandbox.BwrapBackendConfig{DieWithParent: true}
		}
		bcfg.SpaceSocketPath = sockPath
		if sockTarget := strings.TrimSpace(req.SpaceSocketTarget); sockTarget != "" {
			bcfg.SpaceSocketTarget = sockTarget
		}
		mountedSpec.Backend = &forge_sandbox.SandboxSpec_Bwrap{Bwrap: bcfg}
	}
	binPath, args, err := BuildArgs(r.bwrapPath, mountedSpec, req.Devices)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath(binPath); err != nil {
		return nil, errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "bwrap executable %q not found: %v", binPath, err)
	}

	// Take the runtime ID, which must name no other running instance.
	releaseID, err := r.claimRuntimeID(ctx, req.RuntimeID)
	if err != nil {
		return nil, err
	}
	defer releaseID()

	// Configure the subprocess in its own process group with captured or
	// streamed stdout and stderr.
	cmd := exec.Command(binPath, args...) //nolint:gosec // operator-configured bwrap binary and validated args
	configureProcAttr(cmd)
	var combined bytes.Buffer
	if req.Stdout != nil {
		cmd.Stdout = req.Stdout
	} else {
		cmd.Stdout = &combined
	}
	if req.Stderr != nil {
		cmd.Stderr = req.Stderr
	} else {
		cmd.Stderr = &combined
	}

	// Start the bwrap process and register it before returning.
	if err := cmd.Start(); err != nil {
		return nil, errors.Wrap(err, "start bwrap")
	}
	stopTimeout := defaultStopTimeout
	if secs := req.Spec.GetStopTimeoutSeconds(); secs > 0 {
		stopTimeout = time.Duration(secs) * time.Second
	}
	inst := &instance{
		cmd:            cmd,
		reservationKey: req.ReservationObjectKey,
		executionKey:   req.ExecutionObjectKey,
		generation:     req.Generation,
		stopTimeout:    stopTimeout,
		done:           make(chan struct{}),
		exitCode:       -1,
	}
	r.mtx.Lock()
	r.instances[req.RuntimeID] = inst
	r.mtx.Unlock()

	// Reap the subprocess in the background so Stop and Wait both observe exact
	// process termination.
	go func() {
		// Wait for the bwrap process to exit and decode its exit status.
		waitErr := cmd.Wait()
		code := 0
		if waitErr != nil {
			if exitErr, ok := stderrors.AsType[*exec.ExitError](waitErr); ok {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}

		// Record the terminal exit state and wake every Stop or Wait caller.
		inst.mtx.Lock()
		inst.exitCode = code
		inst.output = combined.String()
		inst.waitErr = waitErr
		inst.mtx.Unlock()
		close(inst.done)
	}()

	// Return the durable runtime identity and completion waiter.
	identity := &forge_runtime.BackendRuntimeIdentity{
		Backend:            forge_sandbox.BackendBwrap,
		Id:                 req.RuntimeID,
		StopCommand:        binPath,
		StopTimeoutSeconds: req.Spec.GetStopTimeoutSeconds(),
	}
	return &forge_sandbox.StartResult{
		Identity: identity,
		Wait: func(waitCtx context.Context) (int, string, error) {
			select {
			case <-inst.done:
				inst.mtx.Lock()
				defer inst.mtx.Unlock()
				return inst.exitCode, inst.output, inst.waitErr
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
		return nil, errors.Errorf("bwrap: runtime %q is already running", runtimeID)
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
			return nil, errors.Wrap(err, "bwrap: stop earlier runtime")
		}
	}
	return release, nil
}

// Stop terminates the bwrap process group, waits for confirmed process exit,
// and returns a CleanupReceipt with RuntimeStopped set to true. The instance
// stays tracked in r.instances until exit is confirmed so retries never report
// a false stop.
func (r *Runtime) Stop(ctx context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Look up the instance without deleting it yet; an unknown runtime is
	// already cleaned up.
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

	// Signal the process group if still running and wait for confirmed exit,
	// escalating to SIGKILL after the grace timeout.
	stopped := false
	select {
	case <-inst.done:
		stopped = true
	default:
		if inst.cmd.Process != nil {
			_ = signalProcessGroup(inst.cmd.Process.Pid, syscall.SIGTERM)
		}
		//gostyle:timer deadline
		timer := time.NewTimer(inst.stopTimeout)
		select {
		case <-inst.done:
			timer.Stop()
			stopped = true
		case <-timer.C:
			if inst.cmd.Process != nil {
				_ = signalProcessGroup(inst.cmd.Process.Pid, syscall.SIGKILL)
			}
			select {
			case <-inst.done:
				stopped = true
			case <-ctx.Done():
			}
		case <-ctx.Done():
			timer.Stop()
			if inst.cmd.Process != nil {
				_ = signalProcessGroup(inst.cmd.Process.Pid, syscall.SIGKILL)
			}
			select {
			case <-inst.done:
				stopped = true
			default:
			}
		}
	}

	// Keep the instance tracked when exit is not yet confirmed so retries and
	// pending-stop reconciliation fence capacity accurately.
	if !stopped {
		return &forge_runtime.CleanupReceipt{
			ReservationObjectKey: inst.reservationKey,
			ExecutionObjectKey:   inst.executionKey,
			RuntimeIdentity:      runtimeID,
			Generation:           inst.generation,
			RuntimeStopped:       false,
			Reason:               forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		}, ctx.Err()
	}

	// Remove the confirmed-stopped instance and return its terminal receipt.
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
	}, nil
}

// Attach is not implemented by the headless bwrap process-confinement adapter.
func (r *Runtime) Attach(_ context.Context, _ string, _ *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "bwrap does not support live attachments")
}

// Snapshot is not implemented by the bwrap process-confinement adapter.
func (r *Runtime) Snapshot(_ context.Context, _ string) (*forge_sandbox.SnapshotResult, error) {
	return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "bwrap does not support snapshots")
}

// Restore rejects mismatched ABI versions with ErrAbiMismatch and otherwise
// reports ErrUnsupportedOperation.
func (r *Runtime) Restore(_ context.Context, req *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	if req != nil && req.ExpectedAbiVersion != "" && req.ExpectedAbiVersion != abiVersion {
		return nil, errors.Wrapf(forge_sandbox.ErrAbiMismatch, "checkpoint ABI %q != %q", req.ExpectedAbiVersion, abiVersion)
	}
	return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "bwrap does not support checkpoint restore")
}

// Reconcile reports whether the persisted bwrap runtime is still active.
func (r *Runtime) Reconcile(_ context.Context, identity *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	// Require a bwrap runtime identity.
	if identity == nil || identity.GetBackend() != forge_sandbox.BackendBwrap {
		return nil, errors.New("bwrap: invalid runtime identity")
	}

	// Check whether the tracked process is still running.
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

// BuildArgs translates spec and reserved device nodes into the bwrap executable
// path and argv, enforcing network isolation, explicit mounts, and clean
// environment propagation.
func BuildArgs(defaultBwrapPath string, spec *forge_sandbox.SandboxSpec, devices []string) (string, []string, error) {
	// Validate the spec and select the bwrap executable path.
	if err := spec.Validate(); err != nil {
		return "", nil, err
	}
	binPath := defaultBwrapPath
	if cfg := spec.GetBwrap(); cfg != nil && strings.TrimSpace(cfg.GetBwrapPath()) != "" {
		binPath = cfg.GetBwrapPath()
	}
	if strings.TrimSpace(binPath) == "" {
		binPath = "bwrap"
	}

	// Select the root bind mount. bwrap confines a host root path and refuses
	// guest OS or OCI roots that require s4fs-ns or kvm-qemu.
	hostRoot := "/"
	switch src := spec.GetRoot().GetSource().(type) {
	case *forge_sandbox.SandboxRoot_Host:
		if strings.TrimSpace(src.Host.GetHostPath()) == "" {
			return "", nil, errors.New("bwrap: host root path is required")
		}
		hostRoot = src.Host.GetHostPath()
	case nil:
	default:
		return "", nil, errors.Wrap(forge_sandbox.ErrCapabilitiesUnmet, "bwrap supports only host root filesystems")
	}

	// Configure base namespaces, root bind, /dev, and /proc.
	args := []string{
		"--ro-bind", hostRoot, "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--unshare-pid",
		"--unshare-uts",
		"--unshare-ipc",
		"--new-session",
	}
	if cfg := spec.GetBwrap(); cfg == nil || cfg.GetDieWithParent() {
		args = append(args, "--die-with-parent")
	}

	// Enforce network isolation: both NET_NONE and NET_SPACE_ONLY unshare the
	// network namespace; NET_SPACE_ONLY binds the explicit Space Unix socket.
	switch spec.EffectiveNetworkMode() {
	case forge_sandbox.NetworkMode_NETWORK_MODE_NONE:
		args = append(args, "--unshare-net")
	case forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY:
		cfg := spec.GetBwrap()
		if cfg == nil || strings.TrimSpace(cfg.GetSpaceSocketPath()) == "" {
			return "", nil, errors.New("bwrap: space_socket_path is required for NETWORK_MODE_SPACE_ONLY")
		}
		target := cfg.GetSpaceSocketTarget()
		if target == "" {
			target = "/run/spacewave/space.sock"
		}
		args = append(args, "--unshare-net", "--bind", cfg.GetSpaceSocketPath(), target)
	default:
		return "", nil, errors.Wrapf(forge_sandbox.ErrNetworkModeUnsupported, "bwrap does not support %s", spec.EffectiveNetworkMode().String())
	}

	// Bind reserved GPU or device nodes explicitly.
	for _, dev := range devices {
		if strings.TrimSpace(dev) != "" {
			args = append(args, "--dev-bind", dev, dev)
		}
	}

	// Apply ordered mounts declared in the spec.
	for _, m := range spec.GetMounts() {
		switch m.GetKind() {
		case forge_sandbox.MountKind_MOUNT_KIND_TMPFS:
			args = append(args, "--tmpfs", m.GetTarget())
		case forge_sandbox.MountKind_MOUNT_KIND_UNIXFS:
			return "", nil, errors.Wrap(forge_sandbox.ErrCapabilitiesUnmet, "bwrap does not mount UnixFS keys directly; use s4fs-ns")
		case forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR:
			return "", nil, errors.Wrap(forge_sandbox.ErrCapabilitiesUnmet, "bwrap does not mount Git worktrees; use s4fs-ns")
		default:
			if m.GetReadOnly() {
				args = append(args, "--ro-bind", m.GetSource(), m.GetTarget())
			} else {
				args = append(args, "--bind", m.GetSource(), m.GetTarget())
			}
		}
	}

	// Apply explicit working directory and deterministic environment without
	// leaking host variables.
	workDir := spec.GetWorkdir()
	if workDir == "" {
		workDir = "/"
	}
	args = append(args, "--chdir", workDir, "--clearenv")
	for _, key := range slices.Sorted(maps.Keys(spec.GetEnv())) {
		args = append(args, "--setenv", key, spec.GetEnv()[key])
	}

	// Append the workload entrypoint and arguments.
	args = append(args, "--")
	args = append(args, spec.GetEntrypoint()...)
	args = append(args, spec.GetArgs()...)
	return binPath, args, nil
}

// _ is a type assertion
var _ forge_sandbox.SandboxRuntime = (*Runtime)(nil)
