package wasmvm

import (
	"context"
	"errors"
	"testing"

	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// TestWasmVmRuntimeLifecycle exercises Capabilities, Start, Attach, Snapshot,
// Restore (matching ABI, ABI mismatch fail-closed, and disk-only cold boot),
// Reconcile, and Stop for both WasiVM and V86 engines.
func TestWasmVmRuntimeLifecycle(t *testing.T) {
	// Verify Capabilities advertises ISOLATION_FLOOR_WASM_VM and AbiVersion.
	ctx := t.Context()
	rt := NewDefaultRuntime()
	caps, err := rt.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if caps.GetBackendId() != forge_sandbox.BackendWasmVm {
		t.Fatalf("backend_id = %q, want %q", caps.GetBackendId(), forge_sandbox.BackendWasmVm)
	}
	if caps.GetIsolationFloor() != forge_sandbox.IsolationFloor_ISOLATION_FLOOR_WASM_VM {
		t.Fatalf("isolation_floor = %v, want WASM_VM", caps.GetIsolationFloor())
	}
	if caps.GetAbiVersion() != AbiVersion {
		t.Fatalf("abi_version = %q, want %q", caps.GetAbiVersion(), AbiVersion)
	}

	// Start both a WasiVM instance and a V86 instance behind wasm-vm.
	for _, tc := range []struct {
		runtimeID string
		engine    string
	}{
		{runtimeID: "rt-wasivm-1", engine: EngineWasiVm},
		{runtimeID: "rt-v86-1", engine: EngineV86},
	} {
		spec := testWasmVmSpec(tc.engine)
		res, err := rt.Start(ctx, &forge_sandbox.StartRequest{
			RuntimeID:            tc.runtimeID,
			ReservationObjectKey: "forge/reservation/" + tc.runtimeID,
			ExecutionObjectKey:   "sandbox/" + tc.runtimeID,
			Generation:           1,
			Spec:                 spec,
		})
		if err != nil {
			t.Fatalf("Start(%s): %v", tc.engine, err)
		}
		if res.Identity.GetBackend() != forge_sandbox.BackendWasmVm {
			t.Fatalf("Start(%s) backend = %q", tc.engine, res.Identity.GetBackend())
		}

		// Attach a terminal stream and capture a snapshot while running.
		sess, err := rt.Attach(ctx, tc.runtimeID, &forge_sandbox.Attachment{
			Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_TERMINAL,
			Name: "console",
		})
		if err != nil {
			t.Fatalf("Attach(%s): %v", tc.engine, err)
		}
		_ = sess.Stream.Close()
		snap, err := rt.Snapshot(ctx, tc.runtimeID)
		if err != nil {
			t.Fatalf("Snapshot(%s): %v", tc.engine, err)
		}
		if snap.AbiVersion != AbiVersion || snap.OverlayRootRef == "" {
			t.Fatalf("Snapshot(%s) = %#v", tc.engine, snap)
		}

		// Confirm Reconcile reports running before Stop and stopped after Stop.
		recRunning, err := rt.Reconcile(ctx, res.Identity)
		if err != nil || !recRunning.Running {
			t.Fatalf("Reconcile(running) = %#v, %v", recRunning, err)
		}
		receipt, err := rt.Stop(ctx, tc.runtimeID)
		if err != nil || !receipt.GetRuntimeStopped() {
			t.Fatalf("Stop(%s) = %#v, %v", tc.engine, receipt, err)
		}
		recStopped, err := rt.Reconcile(ctx, res.Identity)
		if err != nil || recStopped.Running || !recStopped.Cleanup.GetRuntimeStopped() {
			t.Fatalf("Reconcile(stopped) = %#v, %v", recStopped, err)
		}
	}

	// Verify Restore enforces ABI mismatch fail-closed unless DiskOnlyColdBoot is set.
	restoreReq := &forge_sandbox.RestoreRequest{
		Start: &forge_sandbox.StartRequest{
			RuntimeID: "rt-restore-1",
			Spec:      testWasmVmSpec(EngineWasiVm),
		},
		CheckpointKey:      "sandbox-checkpoint/cp-1",
		ExpectedAbiVersion: "wasm-vm-v0-old",
	}
	if _, err := rt.Restore(ctx, restoreReq); !errors.Is(err, forge_sandbox.ErrAbiMismatch) {
		t.Fatalf("Restore(mismatch) err = %v, want ErrAbiMismatch", err)
	}
	restoreReq.DiskOnlyColdBoot = true
	restored, err := rt.Restore(ctx, restoreReq)
	if err != nil {
		t.Fatalf("Restore(disk-only cold boot): %v", err)
	}
	if _, err := rt.Stop(ctx, restored.Identity.GetId()); err != nil {
		t.Fatalf("Stop(restored): %v", err)
	}

	// Confirm unknown runtime identity fails Reconcile cleanly when nil.
	if _, err := rt.Reconcile(ctx, &forge_runtime.BackendRuntimeIdentity{}); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
		t.Fatalf("Reconcile(empty) err = %v, want ErrRuntimeNotFound", err)
	}
}

// failOnceStopEngine wraps an Engine and injects one transient Stop failure so
// tests can verify Runtime.Stop retains active state until termination confirms.
type failOnceStopEngine struct {
	Engine
	failedOnce bool
}

// Stop fails on its first call and delegates thereafter.
func (e *failOnceStopEngine) Stop(ctx context.Context, runtimeID string) error {
	if !e.failedOnce {
		e.failedOnce = true
		return errors.New("transient stop failure")
	}
	return e.Engine.Stop(ctx, runtimeID)
}

// TestWasmVmStopFailurePreservesActiveForRetry ensures a failed Stop does not
// drop the active runtime registration before termination is confirmed.
func TestWasmVmStopFailurePreservesActiveForRetry(t *testing.T) {
	ctx := t.Context()
	eng := &failOnceStopEngine{Engine: NewMemoryEngine(EngineWasiVm)}
	rt := NewRuntime(map[string]Engine{EngineWasiVm: eng})

	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID: "rt-retry-stop",
		Spec:      testWasmVmSpec(EngineWasiVm),
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := rt.Stop(ctx, "rt-retry-stop"); err == nil {
		t.Fatal("first Stop unexpectedly succeeded")
	}
	receipt, err := rt.Stop(ctx, "rt-retry-stop")
	if err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("retry Stop = %#v, %v", receipt, err)
	}
}

// testWasmVmSpec builds a valid SandboxSpec targeting the wasm-vm backend.
func testWasmVmSpec(engine string) *forge_sandbox.SandboxSpec {
	return &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Unixfs{
				Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: "vm/image/wasivm/default"},
			},
		},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_WASM_VM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/bin/sh"},
		MilliCpu:       1000,
		MemoryBytes:    512 * 1024 * 1024,
		Backend: &forge_sandbox.SandboxSpec_WasmVm{
			WasmVm: &forge_sandbox.WasmVmBackendConfig{Engine: engine},
		},
	}
}
