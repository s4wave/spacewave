package forge_lib_sandbox_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// blockingRuntime simulates a running sandbox that blocks until Stop is called,
// recording whether Stop ran before Reservation release.
type blockingRuntime struct {
	// backendID is the backend identifier advertised by this test double.
	backendID string
	// floor is the isolation floor advertised by this test double.
	floor forge_sandbox.IsolationFloor
	// started signals when Start has launched a runtime ID.
	started chan string
	// stopped records whether Stop confirmed termination.
	stopped atomic.Bool
	// failStop forces Stop to return RuntimeStopped=false while true.
	failStop atomic.Bool
	// onStart optionally inspects StartRequest (such as RootCursor) and can
	// finish immediately when returning immediate=true.
	onStart func(ctx context.Context, req *forge_sandbox.StartRequest) (immediate bool, output string, err error)
	// exitCode overrides the immediate exit code returned by Wait when non-zero.
	exitCode int

	// mtx guards dones.
	mtx sync.Mutex
	// dones maps active runtime IDs to their completion channels.
	dones map[string]chan struct{}
}

// Capabilities advertises this runtime's backend and floor.
func (r *blockingRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      r.backendID,
		IsolationFloor: r.floor,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		},
		AbiVersion: "test-v1",
	}, nil
}

// Start registers a blocking wait channel and signals r.started.
func (r *blockingRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Allow tests to inspect StartRequest (e.g., RootCursor) and optionally
	// complete immediately.
	if r.onStart != nil {
		immediate, out, err := r.onStart(ctx, req)
		if err != nil {
			return nil, err
		}
		if immediate {
			return &forge_sandbox.StartResult{
				Identity: &forge_runtime.BackendRuntimeIdentity{
					Backend: r.backendID,
					Id:      req.RuntimeID,
				},
				Wait: func(context.Context) (int, string, error) {
					return r.exitCode, out, nil
				},
			}, nil
		}
	}

	// Register a wait channel for this runtime ID.
	done := make(chan struct{})
	r.mtx.Lock()
	if r.dones == nil {
		r.dones = make(map[string]chan struct{})
	}
	r.dones[req.RuntimeID] = done
	r.mtx.Unlock()
	if r.started != nil {
		r.started <- req.RuntimeID
	}

	// Return the runtime identity and a Wait callback that unblocks on Stop or ctx.
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: r.backendID,
			Id:      req.RuntimeID,
		},
		Wait: func(waitCtx context.Context) (int, string, error) {
			select {
			case <-done:
				return 0, "stopped", nil
			case <-waitCtx.Done():
				return -1, "", waitCtx.Err()
			}
		},
	}, nil
}

// Stop closes the runtime's wait channel and returns CleanupReceipt{RuntimeStopped: true}
// unless failStop is armed.
func (r *blockingRuntime) Stop(_ context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Refuse stop while failStop is armed, keeping the runtime tracked.
	if r.failStop.Load() {
		return &forge_runtime.CleanupReceipt{
			RuntimeIdentity: runtimeID,
			RuntimeStopped:  false,
			Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
		}, errors.New("simulated unmount failure")
	}

	// Signal completion for any active waiter and record confirmed stop.
	r.mtx.Lock()
	done, ok := r.dones[runtimeID]
	delete(r.dones, runtimeID)
	r.mtx.Unlock()
	if ok {
		close(done)
	}
	r.stopped.Store(true)
	return &forge_runtime.CleanupReceipt{
		RuntimeIdentity: runtimeID,
		RuntimeStopped:  true,
		Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
	}, nil
}

// Attach returns ErrUnsupportedOperation.
func (r *blockingRuntime) Attach(_ context.Context, _ string, _ *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot returns ErrUnsupportedOperation.
func (r *blockingRuntime) Snapshot(_ context.Context, _ string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore returns ErrUnsupportedOperation.
func (r *blockingRuntime) Restore(_ context.Context, _ *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports stopped.
func (r *blockingRuntime) Reconcile(_ context.Context, _ *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// _ is a type assertion
var _ forge_sandbox.SandboxRuntime = (*blockingRuntime)(nil)
