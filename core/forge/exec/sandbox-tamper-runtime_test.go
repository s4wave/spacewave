//go:build !js && !tinygo

package space_exec

import (
	"context"
	"sync"

	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
)

// tamperSandboxRuntime is a test SandboxRuntime double that invokes a custom
// callback to mutate /out or return a chosen exit code while verifying that
// Stop is always called before Worker ingestion.
type tamperSandboxRuntime struct {
	// run writes simulated untrusted /out contents and returns exitCode and output.
	run func(ctx context.Context, req *forge_sandbox.StartRequest) (int, string, error)
	// unconfirmed has Stop return without an error or a confirmation.
	unconfirmed bool

	// mtx guards stopCount and stoppedBeforeReturn.
	mtx sync.Mutex
	// stopCount counts Stop invocations.
	stopCount int
}

// Capabilities advertises s4fs-ns capabilities.
func (r *tamperSandboxRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      forge_sandbox.BackendS4fsNs,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		},
		AbiVersion: "s4fs-ns-tamper-v1",
	}, nil
}

// Start validates req through sandbox_s4fsns.BuildContainerSpec and runs r.run.
func (r *tamperSandboxRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	cspec, err := sandbox_s4fsns.BuildContainerSpec(req, nil)
	if err != nil {
		return nil, err
	}
	if err := cspec.Validate(); err != nil {
		return nil, err
	}
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendS4fsNs,
			Id:      req.RuntimeID,
		},
		Wait: func(waitCtx context.Context) (int, string, error) {
			return r.run(waitCtx, req)
		},
	}, nil
}

// Stop records sandbox termination.
func (r *tamperSandboxRuntime) Stop(_ context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	r.mtx.Lock()
	r.stopCount++
	r.mtx.Unlock()
	return &forge_runtime.CleanupReceipt{
		RuntimeIdentity: runtimeID,
		RuntimeStopped:  !r.unconfirmed,
		Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
	}, nil
}

// Snapshot is unsupported.
func (r *tamperSandboxRuntime) Snapshot(context.Context, string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unsupported.
func (r *tamperSandboxRuntime) Restore(context.Context, *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Attach is unsupported.
func (r *tamperSandboxRuntime) Attach(context.Context, string, *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports the runtime is stopped.
func (r *tamperSandboxRuntime) Reconcile(_ context.Context, identity *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// stops returns the number of Stop calls observed.
func (r *tamperSandboxRuntime) stops() int {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.stopCount
}

// _ is a type assertion
var _ forge_sandbox.SandboxRuntime = (*tamperSandboxRuntime)(nil)
