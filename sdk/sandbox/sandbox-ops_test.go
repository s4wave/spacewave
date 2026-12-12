package s4wave_sandbox

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	db_world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/hash"
)

// TestSandboxOpsLifecycle verifies creating a spacewave/sandbox object,
// advancing desired state with generation fencing, recording observations, and
// retaining crash artifacts.
func TestSandboxOpsLifecycle(t *testing.T) {
	// Start an in-memory World testbed for sandbox op application.
	ctx := t.Context()
	wtb, err := db_world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()
	ws := world.NewEngineWorldState(wtb.Engine, true)

	// Create a dormant KVM desktop sandbox object.
	const objKey = "sandbox/kvm-desktop"
	now := time.Unix(1733700000, 0).UTC()
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_OsRelease{
				OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/release/latest"},
			},
		},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		MilliCpu:       4000,
		MemoryBytes:    4 * 1024 * 1024 * 1024,
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{Accel: "kvm"},
		},
	}
	createOp := NewCreateSandboxOp(objKey, "KVM Desktop", spec, "", now)
	if _, err := createOp.ApplyWorldOp(ctx, nil, ws, ""); err != nil {
		t.Fatalf("CreateSandboxOp: %v", err)
	}

	// Verify the object type and initial dormant state.
	gotType, err := world_types.GetObjectType(ctx, ws, objKey)
	if err != nil {
		t.Fatalf("GetObjectType: %v", err)
	}
	if gotType != SandboxTypeID {
		t.Fatalf("object type = %q, want %q", gotType, SandboxTypeID)
	}

	// Request a boot transition and verify run_generation increments.
	bootOp := NewSetSandboxStateOp(objKey, SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, now.Add(time.Second))
	if _, err := bootOp.ApplyWorldOp(ctx, nil, ws, ""); err != nil {
		t.Fatalf("SetSandboxStateOp(booting): %v", err)
	}

	// Ignore a stale observation from generation 0 and accept generation 1.
	staleObs := NewRecordSandboxObservationOp(objKey, 0, SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT, now.Add(2*time.Second))
	if _, err := staleObs.ApplyWorldOp(ctx, nil, ws, ""); err != nil {
		t.Fatalf("RecordSandboxObservationOp(stale): %v", err)
	}
	runObs := NewRecordSandboxObservationOp(objKey, 1, SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING, now.Add(3*time.Second))
	runObs.BackendId = forge_sandbox.BackendKvmQemu
	runObs.DeviceKey = "devices/thumper"
	runObs.ActiveCheckpointKey = "sandbox-checkpoint/cp-1"
	runObs.DisplayObjectKey = "display/kvm-desktop"
	runObs.TerminalObjectKey = "terminal/kvm-desktop"
	if _, err := runObs.ApplyWorldOp(ctx, nil, ws, ""); err != nil {
		t.Fatalf("RecordSandboxObservationOp(running): %v", err)
	}

	// Record a crash observation with retained crash log and display thumbnail.
	crashObs := NewRecordSandboxObservationOp(objKey, 1, SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED, now.Add(4*time.Second))
	crashObs.ErrorMessage = "guest kernel panic"
	crashObs.LastCrashLogRef = &block.BlockRef{Hash: &hash.Hash{Hash: []byte{1, 2, 3}}}
	crashObs.LastDisplayThumbnailRef = &block.BlockRef{Hash: &hash.Hash{Hash: []byte{4, 5, 6}}}
	if _, err := crashObs.ApplyWorldOp(ctx, nil, ws, ""); err != nil {
		t.Fatalf("RecordSandboxObservationOp(failed): %v", err)
	}

	// Read back the Sandbox block and assert all persisted fields.
	obj, _, err := resolveSandboxObject(ctx, ws, objKey)
	if err != nil {
		t.Fatalf("resolveSandboxObject: %v", err)
	}
	defer world.ReleaseObjectState(obj)
	var sb *Sandbox
	if _, _, err := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var decErr error
		sb, decErr = block.UnmarshalBlock[Sandbox](ctx, bcs)
		return decErr
	}); err != nil {
		t.Fatalf("UnmarshalBlock: %v", err)
	}
	if sb.GetObservedState() != SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED {
		t.Fatalf("observed_state = %v, want FAILED", sb.GetObservedState())
	}
	if sb.GetRunGeneration() != 1 || sb.GetDeviceKey() != "devices/thumper" || sb.GetBackendId() != forge_sandbox.BackendKvmQemu {
		t.Fatalf("unexpected sandbox metadata: gen=%d device=%q backend=%q", sb.GetRunGeneration(), sb.GetDeviceKey(), sb.GetBackendId())
	}
	if sb.GetActiveCheckpointKey() != "sandbox-checkpoint/cp-1" || len(sb.GetCheckpointKeys()) != 1 {
		t.Fatalf("unexpected checkpoint lineage: active=%q list=%v", sb.GetActiveCheckpointKey(), sb.GetCheckpointKeys())
	}
	if !sb.GetLastCrashLogRef().EqualVT(crashObs.LastCrashLogRef) || !sb.GetLastDisplayThumbnailRef().EqualVT(crashObs.LastDisplayThumbnailRef) {
		t.Fatalf("expected crash log and display thumbnail refs to be retained")
	}
}
