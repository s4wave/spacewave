package forge_lib_sandbox_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world/testbed"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/sirupsen/logrus"
)

// TestControllerPublishesDeclaredOutputsAndExitCodeOnFailure verifies that
// OutputDir bind mounts stage files written by the sandbox workload and publish
// both declared output files and structured exit_code even on non-zero exit.
func TestControllerPublishesDeclaredOutputsAndExitCodeOnFailure(t *testing.T) {
	// Set up an in-memory World stage and fake runtime that writes a declared output and exits 2.
	ctx := t.Context()
	tb := testbed.MustDefault(t, ctx)
	stage, err := tb.Engine.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Release()

	rt := &blockingRuntime{
		backendID: "bwrap",
		floor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		exitCode:  2,
		onStart: func(_ context.Context, req *forge_sandbox.StartRequest) (bool, string, error) {
			// Locate the staged writable OutputDir bind mount and write the declared output file.
			for _, m := range req.Spec.GetMounts() {
				if m.GetTarget() == "/out" && !m.GetReadOnly() {
					if wErr := os.WriteFile(filepath.Join(m.GetSource(), "result.json"), []byte(`{"failed":1}`), 0o644); wErr != nil {
						return false, "", wErr
					}
				}
			}
			return true, "leaf knockout caught\n", nil
		},
	}
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	adm := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, forge_lib_sandbox.NewStopper(reg, nil), time.Minute, time.Hour)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/forge", ClaimID: "claim-outputs"}
	capState, err := adm.ClaimWorkerCapacity(ctx, "worker/forge", ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.ObserveWorker(ctx, "worker/forge", ref, capState.OwnerEpoch, 2000, 4<<30, []string{"bwrap"}, nil); err != nil {
		t.Fatal(err)
	}
	adapter := &worldAdmissionAdapter{adm: adm, workerKey: "worker/forge", ref: ref, epoch: capState.OwnerEpoch}
	le := logrus.NewEntry(logrus.New())

	// Execute the sandbox with declared OutputDir and Outputs and assert both outputs publish on exit 2.
	handle := &fakeHandle{
		execKey:       "exec/sandbox-outputs",
		accessStorage: stage.AccessWorldState,
	}
	ctrl := forge_lib_sandbox.NewController(le, nil, &forge_lib_sandbox.Config{
		OutputDir: "/out",
		Outputs:   []string{"result.json"},
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Entrypoint:     []string{"/bin/false"},
			MilliCpu:       500,
			MemoryBytes:    256 << 20,
		},
	}, adapter, reg, nil)
	if err := ctrl.InitForgeExecController(ctx, forge_target.InputMap{}, handle); err != nil {
		t.Fatal(err)
	}
	err = ctrl.Execute(ctx)
	if err == nil || !strings.Contains(err.Error(), "status 2") {
		t.Fatalf("expected exit status 2 error, got %v", err)
	}
	gotNames := make(map[string]bool, len(handle.outputs))
	for _, v := range handle.outputs {
		gotNames[v.GetName()] = true
	}
	if !gotNames["result.json"] || !gotNames["exit_code"] {
		t.Fatalf("expected result.json and exit_code outputs, got %+v", gotNames)
	}
}
