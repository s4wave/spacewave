//go:build !js

package device_flowgraph

import (
	"context"
	"strings"
	"testing"
	"time"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/quad"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// TestReconcilerProjectsDeviceFillReadiness verifies daemon-side projection of
// DevicePolicy.FillPolicy, O(1) WorkerCapacity active runtime reservation depth
// (excluding standing Flowgraph placement grants), interactive lock state, and
// clean disable-to-nil with zero writes on disabled wakes.
func TestReconcilerProjectsDeviceFillReadiness(t *testing.T) {
	// Seed a World with one ready Device linked to a Forge Worker with declared capacity.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	const workerKey = "forge/worker/fill-test"
	const peerID = "12D3KooWFillReconciler"
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		dev := &s4wave_device.Device{
			PeerId:     peerID,
			Label:      "worker-host",
			SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
			Capabilities: []*s4wave_device.DeviceCapability{{
				Id:    "forge-worker",
				Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
				Label: "Forge Worker",
				State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Link:  &s4wave_device.DeviceCapabilityLink{ObjectKey: workerKey, TypeId: "forge/worker"},
			}},
		}
		_, _, err := world.AccessWorldObject(ctx, ws, testSelfKey, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(dev, true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Claim WorkerCapacity through production WorldRuntimeAdmission.
	admission := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, nil, time.Minute, time.Minute)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: testSelfKey, ClaimID: "claim-fill"}
	claimed, err := admission.ClaimWorkerCapacity(ctx, workerKey, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.ObserveWorker(ctx, workerKey, ref, claimed.OwnerEpoch, 8_000, 8<<30, []string{"host"}, nil); err != nil {
		t.Fatal(err)
	}

	// Build a Reconciler backed by a local PolicyStore and controlled interactive lock.
	stateRoot := t.TempDir()
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	locked := false
	reconciler := &Reconciler{
		forgeWorker: NewForgeWorkerWatch(),
		engine:      tb.Engine,
		policy:      store,
		deviceKey:   testSelfKey,
		peerID:      peerID,
		now:         func() time.Time { return now },
		interactiveLock: func() (bool, string) {
			if locked {
				return true, "interactive desktop lock"
			}
			return false, ""
		},
	}
	readDevice := func() *s4wave_device.Device {
		t.Helper()
		var got *s4wave_device.Device
		if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
			var err error
			got, err = world.LookupObjectBody[s4wave_device.Device](ctx, ws, testSelfKey)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Default disabled policy leaves Device untouched without spurious writes.
	seqBefore, err := tb.Engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := reconciler.project(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if seqAfter, err := tb.Engine.GetSeqno(ctx); err != nil || seqAfter != seqBefore {
		t.Fatalf("disabled fill caused write: seq %d -> %d (err=%v)", seqBefore, seqAfter, err)
	}

	// Add two standing placement grants and one transient runtime reservation:
	// only the transient runtime reservation counts toward ActiveWorkerQueueDepth.
	req := &forge_runtime.ResourceRequest{Backend: "host", MilliCpu: 1_000, MemoryBytes: 1 << 20}
	for _, holder := range []string{"standing/node-a", "standing/node-b"} {
		gq := world.NewGraphQuadWithKeys("flowgraph/main", "<spacewave/flowgraph/placed>", testSelfKey, holder)
		placement := &quad.Quad{
			Subject:   gq.GetSubject(),
			Predicate: gq.GetPredicate(),
			Obj:       gq.GetObj(),
			Label:     gq.GetLabel(),
		}
		if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
			_, err := admission.ReserveInTx(ctx, ws, workerKey, holder, req, &ref, claimed.OwnerEpoch, placement)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	res1, err := admission.Reserve(ctx, workerKey, "exec/fill-1", req)
	if err != nil {
		t.Fatal(err)
	}
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision:   1,
		FillPolicy: &device_policy.DeviceFillPolicy{FillEnabled: true, MaxFillQueueDepth: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := reconciler.project(ctx, nil); err != nil {
		t.Fatal(err)
	}
	dev := readDevice()
	if ok, reason := dev.FillEligible(); !ok {
		t.Fatalf("expected fill eligible with 2 standing grants + 1 runtime job (depth 1/2), got blocked: %s", reason)
	}
	if got := dev.GetLastStatus().GetFillReadiness(); got.GetActiveWorkerQueueDepth() != 1 || got.GetMaxFillQueueDepth() != 2 {
		t.Fatalf("unexpected readiness at depth 1: %+v", got)
	}

	// Interactive lock blocks fill; a second transient runtime job hits cap 2/2;
	// releasing the first runtime job brings depth back down to 1/2.
	locked = true
	if err := reconciler.project(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if ok, reason := readDevice().FillEligible(); ok || !strings.Contains(reason, "interactive") {
		t.Fatalf("expected interactive block, got ok=%v reason=%q", ok, reason)
	}
	locked = false
	if _, err := admission.Reserve(ctx, workerKey, "exec/fill-2", req); err != nil {
		t.Fatal(err)
	}
	if err := reconciler.project(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if ok, reason := readDevice().FillEligible(); ok || !strings.Contains(reason, "queue depth") {
		t.Fatalf("expected queue depth block at 2/2, got ok=%v reason=%q", ok, reason)
	}
	if _, err := admission.StopAndRelease(ctx, ref, claimed.OwnerEpoch, res1.ObjectKey(), res1.Generation); err != nil {
		t.Fatal(err)
	}
	if err := reconciler.project(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if ok, reason := readDevice().FillEligible(); !ok {
		t.Fatalf("expected fill eligible after release brought depth to 1/2, got blocked: %s", reason)
	}

	// Disabling fill clears FillReadiness to nil in one write; subsequent wakes do zero writes.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision:   2,
		FillPolicy: &device_policy.DeviceFillPolicy{FillEnabled: false, MaxFillQueueDepth: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := reconciler.project(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !readDevice().GetLastStatus().GetFillReadiness().IsEmpty() {
		t.Fatalf("disabling fill should clear FillReadiness, got %+v", readDevice().GetLastStatus().GetFillReadiness())
	}
	seqDisabled, err := tb.Engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := reconciler.project(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if seqAfterDisabled, err := tb.Engine.GetSeqno(ctx); err != nil || seqAfterDisabled != seqDisabled {
		t.Fatalf("subsequent wake on disabled Device wrote seq %d -> %d (err=%v)", seqDisabled, seqAfterDisabled, err)
	}

	// Retire the Device while its policy enables fill.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision:   3,
		FillPolicy: &device_policy.DeviceFillPolicy{FillEnabled: true, MaxFillQueueDepth: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Type the record, which retiring requires.
		if err := world_types.SetObjectType(ctx, ws, testSelfKey, s4wave_device.DeviceTypeID); err != nil {
			return err
		}
		_, err := s4wave_device.NewRetireDeviceOp(testSelfKey, now).ApplyWorldOp(ctx, nil, ws, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Its record then stays as the retirement left it.
	if err := reconciler.project(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if retired := readDevice(); !retired.GetLastStatus().GetFillReadiness().IsEmpty() {
		t.Fatalf("projected fill readiness onto a retired Device: %+v", retired.GetLastStatus())
	}
}
