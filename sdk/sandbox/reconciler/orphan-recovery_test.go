//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
)

// TestGracefulCloseTransitionsObservedStateToDormant verifies that Close stops
// every running sandbox, removes its Device display capability, and transitions
// its World ObservedState out of RUNNING to DORMANT.
func TestGracefulCloseTransitionsObservedStateToDormant(t *testing.T) {
	// Set up an in-memory World, Device object, and virtual display registry.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb := world_testbed.MustDefault(t, ctx)
	vreg := display_virtual.NewSessionRegistry()
	SetVirtualDisplayRegistry(vreg)
	t.Cleanup(func() { SetVirtualDisplayRegistry(nil) })

	// Seed the hosting Device and a GUI KVM sandbox.
	const deviceKey = "device/forge"
	const objKey = "sandbox/graceful-close"
	seedDeviceWithCapability(t, ctx, tb.WorldState, deviceKey, nil)
	rt := &fakeSandboxRuntime{}
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	r := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", deviceKey, reg, nil)
	r.displayAttachInterval = 5 * time.Millisecond
	r.displayAttachTimeout = time.Second
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Capabilities:   &forge_sandbox.HardwareCapabilities{GuiWayland: true},
	}
	now := time.Now().UTC()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewCreateSandboxOp(objKey, "Graceful", spec, "", now), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(objKey, stateBooting, "", false, now), ""); err != nil {
		t.Fatal(err)
	}

	// Boot the sandbox to RUNNING and verify Close transitions it to DORMANT.
	if _, err := r.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(boot): %v", err)
	}
	r.Close(ctx)
	sb, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, objKey)
	if err != nil {
		t.Fatal(err)
	}
	if sb.GetObservedState() != stateDormant {
		t.Fatalf("observed_state after Close = %s, want DORMANT", sb.GetObservedState())
	}
	rt.mtx.Lock()
	stops := rt.stops
	rt.mtx.Unlock()
	if stops != 1 {
		t.Fatalf("stops after Close = %d, want 1", stops)
	}
	dev, err := world.LookupObjectBody[s4wave_device.Device](ctx, tb.WorldState, deviceKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.GetCapabilities()) != 0 {
		t.Fatalf("device capabilities after Close = %+v, want empty", dev.GetCapabilities())
	}
}

// TestCrashRestartReapsOrphanedBootingAndRunningSandboxes verifies that a fresh
// Reconciler started after an abrupt daemon crash (without Close) stops any
// lingering runtime, clears stale Device display capabilities, transitions
// orphaned BOOTING and RUNNING sandboxes out of BOOTING/RUNNING to FAILED, and
// does not cycle display attaches on subsequent passes.
func TestCrashRestartReapsOrphanedBootingAndRunningSandboxes(t *testing.T) {
	// Set up an in-memory World with a hosting Device carrying a stale capability.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb := world_testbed.MustDefault(t, ctx)
	const deviceKey = "device/forge"
	const bootingKey = "sandbox/orphaned-booting"
	const runningKey = "sandbox/orphaned-running"
	staleCap := &s4wave_device.DeviceCapability{
		Id:    sandboxDisplayCapabilityID(bootingKey),
		Kind:  s4wave_device.DeviceCapabilityKindDisplay,
		Label: "Orphaned Display",
		State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
	}
	seedDeviceWithCapability(t, ctx, tb.WorldState, deviceKey, staleCap)

	// Seed one sandbox left BOOTING and one left RUNNING by a dead daemon epoch.
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Capabilities:   &forge_sandbox.HardwareCapabilities{GuiWayland: true},
	}
	now := time.Now().UTC()
	applyOp := func(op world.Operation) {
		t.Helper()
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
			t.Fatalf("ApplyWorldOp(%s): %v", op.TypeID(), err)
		}
	}
	applyOp(s4wave_sandbox.NewCreateSandboxOp(bootingKey, "Orphan Booting", spec, "", now))
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(bootingKey, stateBooting, "", false, now))
	bootObs := s4wave_sandbox.NewRecordSandboxObservationOp(bootingKey, 2, stateBooting, now)
	bootObs.BackendId = forge_sandbox.BackendKvmQemu
	bootObs.DeviceKey = deviceKey
	applyOp(bootObs)

	// Seed the second sandbox with desired=RUNNING and observed=RUNNING.
	applyOp(s4wave_sandbox.NewCreateSandboxOp(runningKey, "Orphan Running", spec, "", now))
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(runningKey, stateRunning, "", false, now))
	runObs := s4wave_sandbox.NewRecordSandboxObservationOp(runningKey, 2, stateRunning, now)
	runObs.BackendId = forge_sandbox.BackendKvmQemu
	runObs.DeviceKey = deviceKey
	applyOp(runObs)

	// Construct a fresh Reconciler (simulating daemon restart after SIGKILL) and
	// run two reconcile passes.
	rt := &fakeSandboxRuntime{}
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	restarted := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", deviceKey, reg, nil)
	t.Cleanup(func() { restarted.Close(context.Background()) })
	if _, err := restarted.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(1): %v", err)
	}
	if _, err := restarted.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(2): %v", err)
	}

	// Verify both orphaned sandboxes transitioned to FAILED with zero starts or
	// display attaches, both untracked runtimes were stopped, and the stale
	// Device display capability was removed.
	for _, key := range []string{bootingKey, runningKey} {
		sb, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, key)
		if err != nil {
			t.Fatal(err)
		}
		if sb.GetObservedState() != stateFailed {
			t.Fatalf("%s observed_state = %s, want FAILED", key, sb.GetObservedState())
		}
		if sb.GetErrorMessage() != orphanedDaemonMessage {
			t.Fatalf("%s error_message = %q, want %q", key, sb.GetErrorMessage(), orphanedDaemonMessage)
		}
	}
	rt.mtx.Lock()
	starts, stops, attaches := rt.starts, rt.stops, rt.attaches
	rt.mtx.Unlock()
	if starts != 0 || stops != 2 || attaches != 0 {
		t.Fatalf("starts=%d stops=%d attaches=%d, want 0, 2, 0", starts, stops, attaches)
	}
	dev, err := world.LookupObjectBody[s4wave_device.Device](ctx, tb.WorldState, deviceKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.GetCapabilities()) != 0 {
		t.Fatalf("stale device capabilities remained after crash recovery: %+v", dev.GetCapabilities())
	}

	// Verify a fresh boot request advances RunGeneration and starts cleanly.
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(bootingKey, stateBooting, "", false, now.Add(time.Second)))
	if _, err := restarted.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(fresh boot): %v", err)
	}
	sb, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, bootingKey)
	if err != nil {
		t.Fatal(err)
	}
	if sb.GetObservedState() != stateRunning {
		t.Fatalf("fresh boot observed_state = %s, want RUNNING", sb.GetObservedState())
	}
}

// TestDisplayAttachAbortsOnDeadVMAndNeverCyclesStaleCIDs verifies that display
// attach stops immediately when a VM exits during boot (without waiting out the
// attach timeout), never retries dead CIDs across later passes, and refuses to
// dial untracked or stopped instances at all.
func TestDisplayAttachAbortsOnDeadVMAndNeverCyclesStaleCIDs(t *testing.T) {
	// Set up a GUI sandbox whose Attach always reports ENODEV and whose guest
	// exits shortly after launch.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb := world_testbed.MustDefault(t, ctx)
	rt := &fakeSandboxRuntime{
		attachFail: 1000,
		exit:       make(chan int, 1),
	}
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	r := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/forge", reg, nil)
	r.displayAttachTimeout = 10 * time.Second
	r.displayAttachInterval = 10 * time.Millisecond
	t.Cleanup(func() { r.Close(context.Background()) })

	// Create and request boot for the GUI sandbox.
	const objKey = "sandbox/dead-cid"
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Capabilities:   &forge_sandbox.HardwareCapabilities{GuiWayland: true},
	}
	now := time.Now().UTC()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewCreateSandboxOp(objKey, "Dead CID", spec, "", now), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(objKey, stateBooting, "", false, now), ""); err != nil {
		t.Fatal(err)
	}

	// Crash the guest 30ms into boot and require ReconcilePass to abort display
	// attach well before the 10-second attach timeout.
	go func() {
		time.Sleep(30 * time.Millisecond)
		rt.exit <- 1
	}()
	passCtx, cancelPass := context.WithTimeout(ctx, 2*time.Second)
	defer cancelPass()
	if _, err := r.ReconcilePass(passCtx); err != nil {
		t.Fatalf("ReconcilePass(dead boot): %v", err)
	}
	if passCtx.Err() != nil {
		t.Fatalf("ReconcilePass did not abort before 2s deadline: %v", passCtx.Err())
	}

	// Wait for watchExit to commit FAILED, then run repeated passes and verify
	// zero additional Attach calls occur on the dead sandbox.
	deadline := time.Now().Add(5 * time.Second)
	for {
		sb, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, objKey)
		if err != nil {
			t.Fatal(err)
		}
		if sb.GetObservedState() == stateFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sandbox stayed %s after boot crash, want FAILED", sb.GetObservedState())
		}
		time.Sleep(10 * time.Millisecond)
	}
	rt.mtx.Lock()
	attachesAfterCrash := rt.attaches
	rt.mtx.Unlock()
	for range 3 {
		if _, err := r.ReconcilePass(ctx); err != nil {
			t.Fatalf("ReconcilePass(after crash): %v", err)
		}
	}

	// Verify direct guestAttacher calls against the dead/untracked runtime make
	// zero rt.Attach calls and return ErrRuntimeNotFound immediately.
	attacher := r.newGuestAttacher(objKey, rt, sanitizeSandboxRuntimeID(objKey, 2))
	if _, err := attacher.attach(ctx, &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY,
		Name: objKey,
	}); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
		t.Fatalf("guestAttacher.attach(dead) = %v, want ErrRuntimeNotFound", err)
	}
	rt.mtx.Lock()
	attachesFinal := rt.attaches
	rt.mtx.Unlock()
	if attachesFinal != attachesAfterCrash {
		t.Fatalf("attaches grew from %d to %d after VM exit; dead CIDs must not be retried", attachesAfterCrash, attachesFinal)
	}
}

// seedDeviceWithCapability writes a Device object at deviceKey, optionally
// populated with initialCap.
func seedDeviceWithCapability(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	deviceKey string,
	initialCap *s4wave_device.DeviceCapability,
) {
	// Create the Device block with optional initial capability.
	t.Helper()
	var caps []*s4wave_device.DeviceCapability
	if initialCap != nil {
		caps = []*s4wave_device.DeviceCapability{initialCap}
	}
	dev := &s4wave_device.Device{
		Label:        "Forge Host",
		PeerId:       "12D3KooWQHSBXHA9fbDSScZ7raBvoSC9Xj6LFFayKGrhdE2Jih9d",
		Capabilities: caps,
		UpdatedAt:    timestamp.New(time.Now().UTC()),
	}
	obj, _, err := world.CreateWorldObject(ctx, ws, deviceKey, func(bcs *block.Cursor) error {
		bcs.SetBlock(dev, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatalf("CreateWorldObject(%s): %v", deviceKey, err)
	}
	if err := world_types.SetObjectType(ctx, ws, deviceKey, s4wave_device.DeviceTypeID); err != nil {
		t.Fatalf("SetObjectType(%s): %v", deviceKey, err)
	}
}

// TestCrashRestartReapsOrphanedRestoringAndCanceledRunningSandboxes verifies
// that a restarted Reconciler reaps a sandbox interrupted mid-RESTORING and
// stops the pre-DORMANT generation runtime when a caller cancels a sandbox
// while the previous daemon is dead.
func TestCrashRestartReapsOrphanedRestoringAndCanceledRunningSandboxes(t *testing.T) {
	// Seed a World with one sandbox left RESTORING and one RUNNING sandbox
	// whose desired state switched to DORMANT while the previous daemon was dead.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb := world_testbed.MustDefault(t, ctx)
	const deviceKey = "device/forge"
	const restoringKey = "sandbox/orphaned-restoring"
	const canceledKey = "sandbox/orphaned-canceled"
	seedDeviceWithCapability(t, ctx, tb.WorldState, deviceKey, nil)
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
	}
	now := time.Now().UTC()
	applyOp := func(op world.Operation) {
		t.Helper()
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
			t.Fatalf("ApplyWorldOp(%s): %v", op.TypeID(), err)
		}
	}

	// Seed the mid-RESTORING orphan at generation 2.
	stateRestoring := s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING
	applyOp(s4wave_sandbox.NewCreateSandboxOp(restoringKey, "Orphan Restoring", spec, "sandbox-checkpoint/cp-1", now))
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(restoringKey, stateRestoring, "sandbox-checkpoint/cp-1", false, now))
	restoreObs := s4wave_sandbox.NewRecordSandboxObservationOp(restoringKey, 2, stateRestoring, now)
	restoreObs.BackendId = forge_sandbox.BackendKvmQemu
	restoreObs.DeviceKey = deviceKey
	applyOp(restoreObs)

	// Seed the RUNNING sandbox at generation 2, then cancel it to DORMANT (gen 3).
	applyOp(s4wave_sandbox.NewCreateSandboxOp(canceledKey, "Orphan Canceled", spec, "", now))
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(canceledKey, stateBooting, "", false, now))
	runObs := s4wave_sandbox.NewRecordSandboxObservationOp(canceledKey, 2, stateRunning, now)
	runObs.BackendId = forge_sandbox.BackendKvmQemu
	runObs.DeviceKey = deviceKey
	applyOp(runObs)
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(canceledKey, stateDormant, "", false, now.Add(time.Second)))

	// Run one reconcile pass on a fresh Reconciler simulating daemon restart.
	rt := &fakeSandboxRuntime{}
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	restarted := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", deviceKey, reg, nil)
	t.Cleanup(func() { restarted.Close(context.Background()) })
	if _, err := restarted.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass: %v", err)
	}

	// Confirm the mid-RESTORING orphan transitioned to FAILED and stopped gen 2.
	rt.mtx.Lock()
	stoppedIDs := slices.Clone(rt.stoppedIDs)
	rt.mtx.Unlock()
	restoringSB, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, restoringKey)
	if err != nil {
		t.Fatal(err)
	}
	if restoringSB.GetObservedState() != stateFailed {
		t.Fatalf("%s observed_state = %s, want FAILED", restoringKey, restoringSB.GetObservedState())
	}
	wantRestoringID := sanitizeSandboxRuntimeID(restoringKey, 2)
	if !slices.Contains(stoppedIDs, wantRestoringID) {
		t.Fatalf("stoppedIDs = %v, missing %s", stoppedIDs, wantRestoringID)
	}

	// Confirm the canceled orphan transitioned to DORMANT and stopped gen 2.
	canceledSB, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, canceledKey)
	if err != nil {
		t.Fatal(err)
	}
	if canceledSB.GetObservedState() != stateDormant {
		t.Fatalf("%s observed_state = %s, want DORMANT", canceledKey, canceledSB.GetObservedState())
	}
	wantCanceledID := sanitizeSandboxRuntimeID(canceledKey, 2)
	if !slices.Contains(stoppedIDs, wantCanceledID) {
		t.Fatalf("stoppedIDs = %v, missing pre-DORMANT generation %s", stoppedIDs, wantCanceledID)
	}
}
