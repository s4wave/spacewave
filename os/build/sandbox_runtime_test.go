package os_build_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	"github.com/pkg/errors"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// scriptedSandboxHandler runs one sandbox request inside the test harness and
// returns exit code, combined log output, and an optional startup error.
type scriptedSandboxHandler func(
	ctx context.Context,
	req *forge_sandbox.StartRequest,
	inMounts map[string]string,
	outDir string,
) (int, string, error)

// scriptedSandboxRuntime implements forge_sandbox.SandboxRuntime with
// deterministic fault injection for cross-platform unit tests.
type scriptedSandboxRuntime struct {
	// backendID is the advertised backend identifier (typically "bwrap").
	backendID string
	// handler executes each sandbox request against the staged host bind mounts.
	handler scriptedSandboxHandler
	// blockCh optionally holds Wait open until closed or stopped.
	blockCh chan struct{}
	// startedCh optionally signals when a sandbox instance starts running.
	startedCh chan string

	// mtx guards instances and startCount.
	mtx sync.Mutex
	// instances maps active runtimeID to its stop signal channel.
	instances map[string]chan struct{}
	// startCount counts how many times Start was invoked.
	startCount int
}

// newScriptedSandboxRuntime constructs a scripted bwrap-floor test runtime.
func newScriptedSandboxRuntime(handler scriptedSandboxHandler) *scriptedSandboxRuntime {
	return &scriptedSandboxRuntime{
		backendID: forge_sandbox.BackendBwrap,
		handler:   handler,
		instances: make(map[string]chan struct{}),
	}
}

// Capabilities advertises bwrap isolation floor and offline network support.
func (r *scriptedSandboxRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      r.backendID,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		},
		AbiVersion: "scripted-bwrap-v1",
	}, nil
}

// CheckHost always reports this test runtime available on any host OS.
func (r *scriptedSandboxRuntime) CheckHost(_ context.Context, _ *forge_sandbox.SandboxSpec) error {
	return nil
}

// Start runs handler against the staged input and output bind mounts.
func (r *scriptedSandboxRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Extract read-only input mount sources and the writable /tmp/out host dir.
	inMounts := make(map[string]string)
	var outDir string
	for _, m := range req.MountedSpec().GetMounts() {
		if m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND {
			continue
		}
		if m.GetReadOnly() {
			inMounts[m.GetTarget()] = m.GetSource()
		} else if m.GetTarget() == "/tmp/out" {
			outDir = m.GetSource()
		}
	}

	// Track the running instance so Stop can terminate a blocked sandbox cleanly.
	stopCh := make(chan struct{})
	r.mtx.Lock()
	r.startCount++
	r.instances[req.RuntimeID] = stopCh
	r.mtx.Unlock()
	if r.startedCh != nil {
		select {
		case r.startedCh <- req.RuntimeID:
		default:
		}
	}

	// Execute handler asynchronously when blocking or synchronously otherwise.
	doneCh := make(chan struct{})
	var (
		exitCode int
		output   string
		runErr   error
	)
	go func() {
		defer close(doneCh)
		if r.blockCh != nil {
			select {
			case <-r.blockCh:
			case <-stopCh:
				exitCode = 137
				output = "sandbox terminated on cancel\n"
				return
			case <-ctx.Done():
				exitCode = 137
				runErr = ctx.Err()
				return
			}
		}
		if r.handler != nil {
			exitCode, output, runErr = r.handler(ctx, req, inMounts, outDir)
		}
	}()
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: r.backendID,
			Id:      req.RuntimeID,
		},
		Wait: func(waitCtx context.Context) (int, string, error) {
			select {
			case <-doneCh:
				return exitCode, output, runErr
			case <-waitCtx.Done():
				return -1, "", waitCtx.Err()
			}
		},
	}, nil
}

// Stop signals the tracked runtime instance to terminate and returns a
// confirmed CleanupReceipt.
func (r *scriptedSandboxRuntime) Stop(_ context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	r.mtx.Lock()
	ch, ok := r.instances[runtimeID]
	if ok {
		delete(r.instances, runtimeID)
		close(ch)
	}
	r.mtx.Unlock()
	return &forge_runtime.CleanupReceipt{
		RuntimeIdentity: runtimeID,
		RuntimeStopped:  true,
		Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
	}, nil
}

// Attach is unsupported in this headless test runtime.
func (r *scriptedSandboxRuntime) Attach(_ context.Context, _ string, _ *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unsupported in this headless test runtime.
func (r *scriptedSandboxRuntime) Snapshot(_ context.Context, _ string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unsupported in this headless test runtime.
func (r *scriptedSandboxRuntime) Restore(_ context.Context, _ *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports stopped for any unknown runtime instance.
func (r *scriptedSandboxRuntime) Reconcile(_ context.Context, id *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{
		Running: false,
		Cleanup: &forge_runtime.CleanupReceipt{
			RuntimeIdentity: id.GetId(),
			RuntimeStopped:  true,
			Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		},
	}, nil
}

// Starts returns the total number of sandbox executions started.
func (r *scriptedSandboxRuntime) Starts() int {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.startCount
}

// writeFileRel writes data to base/rel, creating parent directories as needed.
func writeFileRel(base, rel string, data []byte, perm os.FileMode) error {
	full := filepath.Join(base, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return errors.Wrap(err, "mkdir output parent")
	}
	return os.WriteFile(full, data, perm)
}

// _ is a type assertion
var _ forge_sandbox.SandboxRuntime = (*scriptedSandboxRuntime)(nil)
