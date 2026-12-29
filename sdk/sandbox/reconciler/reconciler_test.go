//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/media/display"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_display "github.com/s4wave/spacewave/sdk/display"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
)

// fakeSandboxRuntime implements forge_sandbox.SandboxRuntime for reconciler tests.
type fakeSandboxRuntime struct {
	// mtx guards starts, stops, snapshots, restores, and restoreErr.
	mtx sync.Mutex
	// starts counts Start calls.
	starts int
	// stops counts Stop calls.
	stops int
	// snapshots counts Snapshot calls.
	snapshots int
	// restores counts Restore calls.
	restores int
	// snapshotErr overrides Snapshot's returned error when non-nil.
	snapshotErr error
	// restoreErr overrides Restore's returned error when non-nil.
	restoreErr error
	// stopFail fails the first N Stop calls to simulate a busy mount.
	stopFail int
	// stopped closes on the first Stop that succeeds, when non-nil.
	stopped chan struct{}
	// attachFail fails the first N Attach calls to simulate GuestBridge boot lag.
	attachFail int
	// attaches counts Attach calls.
	attaches int
	// lastStart is the most recent StartRequest.
	lastStart *forge_sandbox.StartRequest
	// exit ends the run that receives from it with the sent status, when non-nil.
	exit chan int
	// lostWrites is what each successful Stop reports as lost.
	lostWrites string
	// stopping receives a value as each Stop begins, when non-nil.
	stopping chan struct{}
	// stoppedIDs records each runtimeID passed to Stop.
	stoppedIDs []string
}

// Capabilities advertises kvm-qemu with GUI and snapshot/restore support.
func (f *fakeSandboxRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:               forge_sandbox.BackendKvmQemu,
		IsolationFloor:          forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		SupportsGuiWayland:      true,
		SupportsSnapshotRestore: true,
		SupportedNetworkModes:   []forge_sandbox.NetworkMode{forge_sandbox.NetworkMode_NETWORK_MODE_NONE},
		AbiVersion:              "kvm-qemu-v1",
	}, nil
}

// Start records the start and returns a cancellable Wait function.
func (f *fakeSandboxRuntime) Start(_ context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	f.mtx.Lock()
	f.starts++
	f.lastStart = req
	f.mtx.Unlock()
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendKvmQemu,
			Id:      req.RuntimeID,
		},
		Wait: func(ctx context.Context) (int, string, error) {
			select {
			case code := <-f.exit:
				return code, "", nil
			case <-ctx.Done():
				return 0, "", ctx.Err()
			}
		},
	}, nil
}

// Stop records the stop and returns a clean CleanupReceipt.
func (f *fakeSandboxRuntime) Stop(ctx context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	// Tell the test.
	if f.stopping != nil {
		f.stopping <- struct{}{}
	}

	// Fail when asked to, or when ctx ends before the runtime stops.
	f.mtx.Lock()
	f.stops++
	f.stoppedIDs = append(f.stoppedIDs, runtimeID)
	shouldFail := f.stopFail > 0 || ctx.Err() != nil
	if f.stopFail > 0 {
		f.stopFail--
	} else if ctx.Err() == nil && f.stopped != nil {
		close(f.stopped)
		f.stopped = nil
	}
	f.mtx.Unlock()
	if shouldFail {
		return &forge_runtime.CleanupReceipt{}, errors.New("unmount root: device or resource busy")
	}
	return &forge_runtime.CleanupReceipt{RuntimeStopped: true, LostWrites: f.lostWrites}, nil
}

// failStops makes the next n Stop calls fail.
func (f *fakeSandboxRuntime) failStops(n int) {
	f.mtx.Lock()
	f.stopFail = n
	f.mtx.Unlock()
}

// Attach returns a live virtual display Session for ATTACHMENT_KIND_DISPLAY,
// optionally failing the first attachFail attempts to simulate guest boot lag.
func (f *fakeSandboxRuntime) Attach(ctx context.Context, _ string, _ *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	f.mtx.Lock()
	f.attaches++
	shouldFail := f.attachFail > 0
	if shouldFail {
		f.attachFail--
	}
	f.mtx.Unlock()
	if shouldFail {
		return nil, errors.New("guestbridge: connect vsock: no such device")
	}
	sess := display_virtual.NewSession(
		ctx,
		display_virtual.CompositorConfig{Kind: display_virtual.CompositorWlrootsHeadless},
		display_virtual.SelectEncoder(false, frametrack.Codec_CODEC_JPEG, false),
		nil,
		nil,
	)
	return &forge_sandbox.AttachSession{
		Kind:           forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY,
		DisplaySession: sess,
		DisplaySource:  sess.Source(),
		NewDisplayInput: func() frametrack.InputSink {
			return sess.NewInput()
		},
		CloseAttachment: sess.Close,
	}, nil
}

// Snapshot records the snapshot and returns a deterministic checkpoint key.
func (f *fakeSandboxRuntime) Snapshot(_ context.Context, _ string) (*forge_sandbox.SnapshotResult, error) {
	f.mtx.Lock()
	f.snapshots++
	err := f.snapshotErr
	f.mtx.Unlock()
	if err != nil {
		return nil, err
	}
	return &forge_sandbox.SnapshotResult{
		CheckpointKey: "sandbox-checkpoint/cp-1",
	}, nil
}

// Restore records the restore and returns restoreErr when configured.
func (f *fakeSandboxRuntime) Restore(_ context.Context, req *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	f.mtx.Lock()
	f.restores++
	err := f.restoreErr
	f.mtx.Unlock()
	if err != nil {
		return nil, err
	}
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendKvmQemu,
			Id:      req.Start.RuntimeID,
		},
		Wait: func(ctx context.Context) (int, string, error) {
			<-ctx.Done()
			return 0, "", ctx.Err()
		},
	}, nil
}

// Reconcile reports no surviving instances.
func (f *fakeSandboxRuntime) Reconcile(_ context.Context, _ *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{}, nil
}

// TestReconcilerReportsStop verifies that the pass that stops a running sandbox
// also reports it stopped, because no other World change may follow.
func TestReconcilerReportsStop(t *testing.T) {
	// Host one sandbox on a fake backend.
	ctx, le := t.Context(), logrus.NewEntry(logrus.New())
	tb := world_testbed.MustDefault(t, ctx)
	runtime := &fakeSandboxRuntime{}
	registry, err := forge_sandbox.NewRegistry(ctx, runtime)
	if err != nil {
		t.Fatal(err)
	}
	reconciler := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/thumper", registry, nil)
	t.Cleanup(func() { reconciler.Close(context.Background()) })
	const key = "sandbox/stop"
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Backend:        &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{Accel: "kvm"}},
	}

	// Create it.
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewCreateSandboxOp(key, "stop", spec, "", time.Now()), ""); err != nil {
		t.Fatal(err)
	}

	// Each request takes one pass, and a failed stop changes nothing.
	for _, step := range []struct {
		request, want s4wave_sandbox.SandboxLifecycleState
		failStops     int
	}{
		{request: s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, want: s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING},
		{request: s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT, want: s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING, failStops: 1},
		{request: s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT, want: s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT},
	} {
		runtime.failStops(step.failStops)
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(key, step.request, "", false, time.Now()), ""); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.ReconcilePass(ctx); (err != nil) != (step.failStops != 0) {
			t.Fatalf("pass with %d failing stops: %v", step.failStops, err)
		}
		sandbox, err := world.LookupObjectBody[s4wave_sandbox.Sandbox](ctx, tb.WorldState, key)
		if err != nil {
			t.Fatal(err)
		}
		if sandbox.GetObservedState() != step.want {
			t.Fatalf("after a request for %s the sandbox is %s", step.request, sandbox.GetObservedState())
		}
	}
	if runtime.stops != 2 {
		t.Fatalf("%d stops", runtime.stops)
	}
}

// TestReconcilerLifecycle verifies that Reconciler drives BOOTING -> RUNNING
// (with virtual display registration and Display World object), SNAPSHOTTING,
// RESTORING (including ABI_MISMATCH), and DORMANT.
func TestReconcilerLifecycle(t *testing.T) {
	// Set up an in-memory World, virtual display registry, and fake KVM backend.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.StandardLogger())
	btb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatalf("hydra testbed: %v", err)
	}
	t.Cleanup(btb.Release)
	tb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatalf("world testbed: %v", err)
	}
	t.Cleanup(tb.Release)
	vreg := display_virtual.NewSessionRegistry()
	SetVirtualDisplayRegistry(vreg)
	t.Cleanup(func() { SetVirtualDisplayRegistry(nil) })

	fakeRT := &fakeSandboxRuntime{attachFail: 2}
	reg, err := forge_sandbox.NewRegistry(ctx, fakeRT)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	reconciler := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/thumper", reg, nil)
	reconciler.displayAttachInterval = 5 * time.Millisecond
	reconciler.displayAttachTimeout = 2 * time.Second
	t.Cleanup(func() { reconciler.Close(context.Background()) })

	// Seed a hosting Device object so virtual display capability publication is exercised.
	deviceKey := "device/thumper"
	readDevice := func() *s4wave_device.Device {
		t.Helper()
		obj, ok, err := tb.WorldState.GetObject(ctx, deviceKey)
		if err != nil || !ok {
			t.Fatalf("GetObject(%s): ok=%v err=%v", deviceKey, ok, err)
		}
		defer world.ReleaseObjectState(obj)
		var dev *s4wave_device.Device
		if _, _, err := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			var decErr error
			dev, decErr = block.UnmarshalBlock[s4wave_device.Device](ctx, bcs)
			return decErr
		}); err != nil {
			t.Fatalf("UnmarshalBlock(%s): %v", deviceKey, err)
		}
		return dev
	}
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(txCtx context.Context, tx world.WorldState) error {
		dev := &s4wave_device.Device{
			Label:  "thumper",
			PeerId: "12D3KooWQHSBXHA9fbDSScZ7raBvoSC9Xj6LFFayKGrhdE2Jih9d",
		}
		obj, err := tx.CreateObject(txCtx, deviceKey, nil)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = world.AccessObjectState(txCtx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(dev, true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatalf("seed device: %v", err)
	}

	// Create a GUI KVM spacewave/sandbox object and request BOOTING.
	objKey := "sandbox/kvm-desktop-1"
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       2000,
		MemoryBytes:    1024 << 20,
		Capabilities:   &forge_sandbox.HardwareCapabilities{GuiWayland: true},
		Backend:        &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{Accel: "kvm"}},
	}
	now := time.Now().UTC()
	applyOp := func(op world.Operation) {
		t.Helper()
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
			t.Fatalf("ApplyWorldOp(%s): %v", op.TypeID(), err)
		}
	}
	readSandbox := func() *s4wave_sandbox.Sandbox {
		t.Helper()
		obj, ok, err := tb.WorldState.GetObject(ctx, objKey)
		if err != nil || !ok {
			t.Fatalf("GetObject(%s): ok=%v err=%v", objKey, ok, err)
		}
		defer world.ReleaseObjectState(obj)
		var sb *s4wave_sandbox.Sandbox
		if _, _, err := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			var decErr error
			sb, decErr = block.UnmarshalBlock[s4wave_sandbox.Sandbox](ctx, bcs)
			return decErr
		}); err != nil {
			t.Fatalf("UnmarshalBlock(%s): %v", objKey, err)
		}
		return sb
	}

	applyOp(s4wave_sandbox.NewCreateSandboxOp(objKey, "KVM Desktop", spec, "", now))
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, now))
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(boot): %v", err)
	}

	// Verify RUNNING observation, Display object creation, and SessionRegistry entry.
	sb := readSandbox()
	if sb.GetObservedState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING {
		t.Fatalf("observed state = %s, want RUNNING", sb.GetObservedState())
	}
	if sb.GetDisplayObjectKey() != objKey+"/display" {
		t.Fatalf("display_object_key = %q, want %q", sb.GetDisplayObjectKey(), objKey+"/display")
	}
	dispObj, ok, err := tb.WorldState.GetObject(ctx, sb.GetDisplayObjectKey())
	if err != nil || !ok {
		t.Fatalf("GetObject(display): ok=%v err=%v", ok, err)
	}
	var disp *s4wave_display.Display
	if _, _, err := world.AccessObjectState(ctx, dispObj, false, func(bcs *block.Cursor) error {
		var decErr error
		disp, decErr = block.UnmarshalBlock[s4wave_display.Display](ctx, bcs)
		return decErr
	}); err != nil {
		world.ReleaseObjectState(dispObj)
		t.Fatalf("UnmarshalBlock(display): %v", err)
	}
	world.ReleaseObjectState(dispObj)
	if _, registered := vreg.Lookup(disp.GetCapabilityId()); !registered {
		t.Fatalf("SessionRegistry missing capability %q", disp.GetCapabilityId())
	}
	dev := readDevice()
	var foundCap *s4wave_device.DeviceCapability
	for _, cap := range dev.GetCapabilities() {
		if cap.GetId() == disp.GetCapabilityId() && cap.GetKind() == s4wave_device.DeviceCapabilityKindDisplay {
			foundCap = cap
			break
		}
	}
	if foundCap == nil || !s4wave_device.DeviceCapabilityIsSelectable(foundCap) {
		t.Fatalf("Device missing selectable display capability %q: %+v", disp.GetCapabilityId(), dev.GetCapabilities())
	}
	if got, want := foundCap.GetLink().GetProtocolId(), string(display.ControlProtocolID(disp.GetCapabilityId())); got != want {
		t.Fatalf("Device display protocol_id = %q, want %q", got, want)
	}

	// Simulate a Worker restart / World checkpoint replacement while the sandbox
	// still has desired=BOOTING and observed=RUNNING: closing the old reconciler
	// tears down the VM and unpublishes the Device capability, and a fresh
	// reconciler must automatically restart the VM and re-publish the display.
	reconciler.Close(ctx)
	reconciler2 := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/thumper", reg, nil)
	reconciler2.displayAttachInterval = 5 * time.Millisecond
	reconciler2.displayAttachTimeout = 2 * time.Second
	t.Cleanup(func() { reconciler2.Close(context.Background()) })
	if _, err := reconciler2.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(restart recovery): %v", err)
	}
	fakeRT.mtx.Lock()
	startsAfterRestart := fakeRT.starts
	fakeRT.mtx.Unlock()
	if startsAfterRestart != 2 {
		t.Fatalf("starts after worker restart = %d, want 2", startsAfterRestart)
	}
	dev = readDevice()
	recoveredCap := false
	for _, cap := range dev.GetCapabilities() {
		if cap.GetId() == disp.GetCapabilityId() && s4wave_device.DeviceCapabilityIsSelectable(cap) {
			recoveredCap = true
			break
		}
	}
	if !recoveredCap {
		t.Fatalf("Device missing re-published display capability %q after worker restart", disp.GetCapabilityId())
	}

	// Verify a second Worker whose PolicyConsent denies kvm-qemu skips the
	// unpinned KVM sandbox without overwriting observed_state=RUNNING with FAILED.
	denyingReconciler := New(le, nil, tb.Engine, tb.WorldState, peer.ID("mac-peer"), "forge/worker/mac", "device/mac", reg, denyAllConsent{})
	t.Cleanup(func() { denyingReconciler.Close(context.Background()) })
	if _, err := denyingReconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(denying worker): %v", err)
	}
	sb = readSandbox()
	if sb.GetObservedState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING {
		t.Fatalf("observed state after non-KVM worker pass = %s, want RUNNING", sb.GetObservedState())
	}
	reconciler = reconciler2

	// Trigger SNAPSHOTTING and confirm active_checkpoint_key is recorded,
	// desired_state settles to RUNNING, and a repeat pass does not re-snapshot.
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_SNAPSHOTTING, "", false, now.Add(time.Second)))
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(snapshot): %v", err)
	}
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(snapshot repeat): %v", err)
	}
	sb = readSandbox()
	if sb.GetActiveCheckpointKey() != "sandbox-checkpoint/cp-1" {
		t.Fatalf("active_checkpoint_key = %q, want sandbox-checkpoint/cp-1", sb.GetActiveCheckpointKey())
	}
	if sb.GetDesiredState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING {
		t.Fatalf("desired_state after snapshot = %s, want RUNNING", sb.GetDesiredState())
	}
	fakeRT.mtx.Lock()
	gotSnapshots := fakeRT.snapshots
	fakeRT.snapshotErr = errors.New("overlay_root_ref is required")
	fakeRT.mtx.Unlock()
	if gotSnapshots != 1 {
		t.Fatalf("snapshots = %d, want 1", gotSnapshots)
	}

	// Trigger a failing SNAPSHOTTING request and confirm it settles without looping.
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_SNAPSHOTTING, "", false, now.Add(1500*time.Millisecond)))
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(snapshot fail): %v", err)
	}
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(snapshot fail repeat): %v", err)
	}
	sb = readSandbox()
	if sb.GetDesiredState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING {
		t.Fatalf("desired_state after failed snapshot = %s, want RUNNING", sb.GetDesiredState())
	}
	fakeRT.mtx.Lock()
	gotSnapshots = fakeRT.snapshots
	fakeRT.snapshotErr = nil
	fakeRT.mtx.Unlock()
	if gotSnapshots != 2 {
		t.Fatalf("snapshots after failed attempt = %d, want 2", gotSnapshots)
	}

	// Trigger RESTORING with an ABI mismatch and confirm ABI_MISMATCH settles without looping.
	fakeRT.mtx.Lock()
	fakeRT.restoreErr = errors.Wrap(forge_sandbox.ErrAbiMismatch, "host abi mismatch")
	fakeRT.mtx.Unlock()
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING, "sandbox-checkpoint/cp-1", false, now.Add(2*time.Second)))
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(restore abi mismatch): %v", err)
	}
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(restore abi mismatch repeat): %v", err)
	}
	sb = readSandbox()
	if sb.GetObservedState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_ABI_MISMATCH {
		t.Fatalf("observed state = %s, want ABI_MISMATCH", sb.GetObservedState())
	}
	if sb.GetDesiredState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_ABI_MISMATCH {
		t.Fatalf("desired state after restore abi mismatch = %s, want ABI_MISMATCH", sb.GetDesiredState())
	}
	fakeRT.mtx.Lock()
	gotRestores := fakeRT.restores
	fakeRT.mtx.Unlock()
	if gotRestores != 1 {
		t.Fatalf("restores = %d, want 1", gotRestores)
	}

	// Trigger DORMANT stop and verify clean observation.
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT, "", false, now.Add(3*time.Second)))
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(stop): %v", err)
	}
	sb = readSandbox()
	if sb.GetObservedState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT {
		t.Fatalf("observed state = %s, want DORMANT", sb.GetObservedState())
	}
	dev = readDevice()
	for _, cap := range dev.GetCapabilities() {
		if cap.GetId() == disp.GetCapabilityId() {
			t.Fatalf("Device still publishes display capability %q after stop", disp.GetCapabilityId())
		}
	}

	// Boot the sandbox again, delete its object while it runs, and verify that
	// the next pass stops the runtime and withdraws the display capability.
	applyOp(s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, now.Add(4*time.Second)))
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(boot before delete): %v", err)
	}
	fakeRT.mtx.Lock()
	stopsBeforeDelete := fakeRT.stops
	fakeRT.mtx.Unlock()
	if deleted, err := tb.WorldState.DeleteObject(ctx, objKey); err != nil || !deleted {
		t.Fatalf("DeleteObject(%s): deleted=%v err=%v", objKey, deleted, err)
	}
	for range 2 {
		if _, err := reconciler.ReconcilePass(ctx); err != nil {
			t.Fatalf("ReconcilePass(delete): %v", err)
		}
	}
	fakeRT.mtx.Lock()
	stopsAfterDelete := fakeRT.stops
	fakeRT.mtx.Unlock()
	if stopsAfterDelete != stopsBeforeDelete+1 {
		t.Fatalf("stops after delete = %d, want %d", stopsAfterDelete, stopsBeforeDelete+1)
	}
	for _, cap := range readDevice().GetCapabilities() {
		if cap.GetId() == disp.GetCapabilityId() {
			t.Fatalf("Device still publishes display capability %q after delete", disp.GetCapabilityId())
		}
	}
}

// denyAllConsent rejects every sandbox backend with ErrPolicyDenied.
type denyAllConsent struct{}

// CheckConsent always returns ErrPolicyDenied.
func (denyAllConsent) CheckConsent(_ context.Context, _, backendID string, _ *forge_sandbox.SandboxSpec) error {
	return errors.Wrapf(forge_sandbox.ErrPolicyDenied, "backend %q denied", backendID)
}

// TestReconcilerResolvesUnixfsCursors verifies the reconciler opens a Space
// UnixFS root and mount for Start, releases them on stop, and fails the run
// when the root object is missing.
func TestReconcilerResolvesUnixfsCursors(t *testing.T) {
	// Set up an in-memory World with one UnixFS object and a fake backend.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.StandardLogger())
	btb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatalf("hydra testbed: %v", err)
	}
	t.Cleanup(btb.Release)
	tb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatalf("world testbed: %v", err)
	}
	t.Cleanup(tb.Release)
	now := time.Now().UTC()
	if _, _, err := unixfs_world.FsInit(ctx, tb.WorldState, "", "fs/root", unixfs_world.FSType_FSType_FS_NODE, nil, false, now); err != nil {
		t.Fatalf("FsInit: %v", err)
	}
	fakeRT := &fakeSandboxRuntime{}
	reg, err := forge_sandbox.NewRegistry(ctx, fakeRT)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	reconciler := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/thumper", reg, nil)
	t.Cleanup(func() { reconciler.Close(context.Background()) })

	// Boot a sandbox whose root and one mount are the UnixFS object.
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Unixfs{Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: "fs/root"}},
		},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/root", Target: "/data", ReadOnly: true},
		},
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{Accel: "kvm"}},
	}
	boot := func(objKey string, spec *forge_sandbox.SandboxSpec) {
		t.Helper()
		for _, op := range []world.Operation{
			s4wave_sandbox.NewCreateSandboxOp(objKey, objKey, spec, "", now),
			s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, now),
		} {
			if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
				t.Fatalf("ApplyWorldOp(%s): %v", op.TypeID(), err)
			}
		}
		if _, err := reconciler.ReconcilePass(ctx); err != nil {
			t.Fatalf("ReconcilePass: %v", err)
		}
	}
	boot("sandbox/fs-1", spec)
	fakeRT.mtx.Lock()
	req := fakeRT.lastStart
	fakeRT.mtx.Unlock()
	if req == nil || req.RootCursor == nil || req.MountCursors["/data"] == nil {
		t.Fatalf("start request cursors not resolved: %+v", req)
	}
	root, ok := req.RootCursor.(*unixfs_world.FSCursor)
	if !ok || root.CheckReleased() {
		t.Fatalf("root cursor = %T released=%v, want a live *FSCursor", req.RootCursor, ok && root.CheckReleased())
	}

	// Stopping the sandbox releases the cursors after the runtime stops.
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, s4wave_sandbox.NewSetSandboxStateOp(
		"sandbox/fs-1", s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT, "", false, now,
	), ""); err != nil {
		t.Fatalf("stop op: %v", err)
	}
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatalf("ReconcilePass(stop): %v", err)
	}
	if !root.CheckReleased() {
		t.Fatal("root cursor still open after stop")
	}

	// A missing root object fails the run without calling Start.
	missing := spec.CloneVT()
	missing.Root.GetUnixfs().ObjectKey = "fs/missing"
	fakeRT.mtx.Lock()
	startsBefore := fakeRT.starts
	fakeRT.mtx.Unlock()
	boot("sandbox/fs-2", missing)
	fakeRT.mtx.Lock()
	startsAfter := fakeRT.starts
	fakeRT.mtx.Unlock()
	if startsAfter != startsBefore {
		t.Fatalf("Start called for a missing root")
	}
	obj, found, err := tb.WorldState.GetObject(ctx, "sandbox/fs-2")
	if err != nil || !found {
		t.Fatalf("GetObject: found=%v err=%v", found, err)
	}
	defer world.ReleaseObjectState(obj)
	var sb *s4wave_sandbox.Sandbox
	if _, _, err := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var decErr error
		sb, decErr = block.UnmarshalBlock[s4wave_sandbox.Sandbox](ctx, bcs)
		return decErr
	}); err != nil {
		t.Fatalf("UnmarshalBlock: %v", err)
	}
	if sb.GetObservedState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED {
		t.Fatalf("observed = %s, want FAILED", sb.GetObservedState())
	}
}

// unreliableEngine fails World reads on request to simulate a transient error.
type unreliableEngine struct {
	world.Engine
	// failOpen fails NewTransaction for a read.
	failOpen atomic.Bool
	// failedOpens counts the reads failOpen failed.
	failedOpens atomic.Int64
	// failRead fails each object read inside a read transaction.
	failRead atomic.Bool
}

// NewTransaction opens a transaction unless a read was asked to fail.
func (e *unreliableEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	// Fail the open of a read.
	if !write && e.failOpen.Load() {
		e.failedOpens.Add(1)
		return nil, errors.New("open read transaction: connection reset")
	}

	// Open the transaction and fail its object reads when asked.
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || write || !e.failRead.Load() {
		return tx, err
	}
	return &unreliableTx{Tx: tx}, nil
}

// unreliableTx is a read transaction whose object reads fail.
type unreliableTx struct {
	world.Tx
}

// GetObject always fails.
func (*unreliableTx) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	return nil, false, errors.New("read object: connection reset")
}

// TestReconcilerStopsDeletedSandbox verifies one pass stops a running sandbox
// whose object was deleted, a failed read stops nothing, a stop that failed is
// retried, and a new object created under the key of a deleted one starts its
// own instance and never uses the old one.
func TestReconcilerStopsDeletedSandbox(t *testing.T) {
	// Set up an in-memory World.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.StandardLogger())
	btb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatalf("hydra testbed: %v", err)
	}
	t.Cleanup(btb.Release)
	tb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatalf("world testbed: %v", err)
	}
	t.Cleanup(tb.Release)

	// Reconcile that World with a backend that counts its calls.
	fakeRT := &fakeSandboxRuntime{}
	reg, err := forge_sandbox.NewRegistry(ctx, fakeRT)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	engine := &unreliableEngine{Engine: tb.Engine}
	reconciler := New(le, nil, engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/thumper", reg, nil)
	t.Cleanup(func() { reconciler.Close(context.Background()) })

	// create applies the ops that create the sandbox and request state at now.
	const objKey = "sandbox/deleted-1"
	const booting = s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING
	create := func(now time.Time, state s4wave_sandbox.SandboxLifecycleState) {
		t.Helper()
		for _, op := range []world.Operation{
			s4wave_sandbox.NewCreateSandboxOp(objKey, objKey, &forge_sandbox.SandboxSpec{
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
				Entrypoint:     []string{"/init"},
				MilliCpu:       1000,
				MemoryBytes:    256 << 20,
			}, "", now),
			s4wave_sandbox.NewSetSandboxStateOp(objKey, state, "", false, now),
		} {
			if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
				t.Fatalf("ApplyWorldOp(%s): %v", op.TypeID(), err)
			}
		}
	}

	// remove deletes the sandbox object.
	remove := func() {
		t.Helper()
		if deleted, err := tb.WorldState.DeleteObject(ctx, objKey); err != nil || !deleted {
			t.Fatalf("DeleteObject: deleted=%v err=%v", deleted, err)
		}
	}

	// pass runs one reconcile pass and checks whether it failed, the calls made
	// so far and whether an instance is still tracked.
	pass := func(step string, wantErr bool, wantStarts, wantStops int, wantActive bool) {
		// Run the pass.
		t.Helper()
		if _, err := reconciler.ReconcilePass(ctx); (err != nil) != wantErr {
			t.Fatalf("%s: ReconcilePass: %v, want error %v", step, err, wantErr)
		}

		// Compare the backend's calls and the tracked instance.
		fakeRT.mtx.Lock()
		starts, stops := fakeRT.starts, fakeRT.stops
		fakeRT.mtx.Unlock()
		reconciler.mtx.Lock()
		_, active := reconciler.active[objKey]
		reconciler.mtx.Unlock()
		if starts != wantStarts || stops != wantStops || active != wantActive {
			t.Fatalf("%s: starts=%d stops=%d active=%v, want %d, %d, %v",
				step, starts, stops, active, wantStarts, wantStops, wantActive)
		}
	}

	// A read that fails leaves a live sandbox running.
	now := time.Now().UTC()
	create(now, booting)
	pass("boot", false, 1, 0, true)
	engine.failOpen.Store(true)
	pass("failed open", true, 1, 0, true)
	engine.failOpen.Store(false)

	// So does a read that fails partway.
	engine.failRead.Store(true)
	pass("failed read", true, 1, 0, true)
	engine.failRead.Store(false)
	pass("read recovered", false, 1, 0, true)

	// A deleted object's instance stops in the first pass that reads the World,
	// and only once.
	remove()
	engine.failOpen.Store(true)
	pass("failed open after delete", true, 1, 0, true)
	engine.failOpen.Store(false)
	pass("delete", false, 1, 1, false)
	pass("after delete", false, 1, 1, false)

	// A stop that fails keeps the instance for the next pass.
	create(now.Add(time.Second), booting)
	pass("boot again", false, 2, 1, true)
	fakeRT.failStops(1)
	remove()
	pass("failed stop", true, 2, 2, true)
	pass("retried stop", false, 2, 3, false)

	// An object created under a deleted key before the pass replaces the old
	// instance with its own.
	create(now.Add(2*time.Second), booting)
	pass("boot before replacement", false, 3, 3, true)
	remove()
	create(now.Add(3*time.Second), booting)
	pass("replacement", false, 4, 4, true)

	// Replace the object while its instance fails to stop.
	fakeRT.failStops(1)
	remove()
	create(now.Add(4*time.Second), s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_SNAPSHOTTING)
	pass("replacement after failed stop", true, 4, 5, true)

	// Require that the replacement did not snapshot the old instance.
	fakeRT.mtx.Lock()
	snapshots := fakeRT.snapshots
	fakeRT.mtx.Unlock()
	if snapshots != 0 {
		t.Fatalf("snapshots = %d, want none of the deleted object's instance", snapshots)
	}
	pass("old instance stopped", false, 4, 6, false)
}
