package forge_lib_sandbox_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/fstest"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/sirupsen/logrus"
)

// TestControllerCleanupReceiptFencingAndNoDowngrade proves that requesting
// NATIVE_KVM on a bwrap/s4fs-ns host fails closed without debiting capacity,
// and that mid-run cancellation confirms CleanupReceipt before releasing the
// Reservation back into WorkerCapacity.
func TestControllerCleanupReceiptFencingAndNoDowngrade(t *testing.T) {
	// Set up a real World testbed and forge/runtime admission ledger with 1 GPU.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	rt := &blockingRuntime{
		backendID: forge_sandbox.BackendBwrap,
		floor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		started:   make(chan string, 1),
	}
	s4fsRT := &blockingRuntime{
		backendID: forge_sandbox.BackendS4fsNs,
		floor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
	}
	reg, err := forge_sandbox.NewRegistry(ctx, rt, s4fsRT)
	if err != nil {
		t.Fatal(err)
	}
	stopper := forge_lib_sandbox.NewStopper(reg, nil)
	adm := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, stopper, time.Minute, time.Hour)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/forge", ClaimID: "claim-1"}
	capState, err := adm.ClaimWorkerCapacity(ctx, "worker/forge", ref)
	if err != nil {
		t.Fatal(err)
	}
	cards := []*s4wave_device.GraphicsCard{
		{
			Id:          "0000:03:00.0",
			Vendor:      s4wave_device.GraphicsCardVendor_GRAPHICS_CARD_VENDOR_AMD,
			MemoryBytes: 16 << 30,
			DevicePaths: []string{"/dev/dri/renderD128"},
		},
	}
	backends := []string{forge_sandbox.BackendBwrap, forge_sandbox.BackendS4fsNs}
	if _, err := adm.ObserveWorker(ctx, "worker/forge", ref, capState.OwnerEpoch, 4000, 8<<30, backends, cards); err != nil {
		t.Fatal(err)
	}
	adapter := &worldAdmissionAdapter{adm: adm, workerKey: "worker/forge", ref: ref, epoch: capState.OwnerEpoch}
	le := logrus.NewEntry(logrus.New())

	// Requesting NATIVE_KVM fails closed without touching WorkerCapacity.
	kvmCtrl := forge_lib_sandbox.NewController(le, nil, &forge_lib_sandbox.Config{
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
			Entrypoint:     []string{"/bin/true"},
			MilliCpu:       1000,
			MemoryBytes:    1 << 30,
		},
	}, adapter, reg, nil)
	if err := kvmCtrl.InitForgeExecController(ctx, nil, &fakeHandle{execKey: "exec/kvm-denied"}); err != nil {
		t.Fatal(err)
	}
	if err := kvmCtrl.Execute(ctx); !errors.Is(err, forge_sandbox.ErrIsolationFloorUnmet) {
		t.Fatalf("Execute(NATIVE_KVM) err = %v, want ErrIsolationFloorUnmet", err)
	}

	// Start a bwrap workload requesting CPU, memory, and 1 GPU card, then
	// cancel mid-run and verify CleanupReceipt fencing restores exact capacity.
	runCtrl := forge_lib_sandbox.NewController(le, nil, &forge_lib_sandbox.Config{
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			Entrypoint:     []string{"/bin/sleep", "30"},
			MilliCpu:       1000,
			MemoryBytes:    1 << 30,
			Capabilities: &forge_sandbox.HardwareCapabilities{
				GpuCards: &s4wave_device.GraphicsCardRequest{Count: 1},
			},
		},
	}, adapter, reg, nil)
	if err := runCtrl.InitForgeExecController(ctx, nil, &fakeHandle{execKey: "exec/cancel-fence"}); err != nil {
		t.Fatal(err)
	}
	execCtx, cancelExec := context.WithCancel(ctx)
	execDone := make(chan error, 1)
	go func() {
		execDone <- runCtrl.Execute(execCtx)
	}()

	// Wait until the runtime is active and confirm capacity is debited.
	<-rt.started
	activeCap, err := adm.LookupWorkerCapacityAdmission(ctx, "worker/forge")
	if err != nil {
		t.Fatal(err)
	}
	if activeCap.MilliCpuReserved != 1000 || activeCap.MemoryBytesReserved != 1<<30 || len(activeCap.ReservedCardIds) != 1 {
		t.Fatalf("unexpected active capacity while running: %+v", activeCap)
	}

	// Cancel mid-run and verify runtime Stop confirmed before Reservation release.
	cancelExec()
	if err := <-execDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on mid-run cancel, got %v", err)
	}
	if !rt.stopped.Load() {
		t.Fatal("runtime was not stopped before capacity release")
	}
	restoredCap, err := adm.LookupWorkerCapacityAdmission(ctx, "worker/forge")
	if err != nil {
		t.Fatal(err)
	}
	if restoredCap.MilliCpuReserved != 0 || restoredCap.MemoryBytesReserved != 0 || len(restoredCap.ReservedCardIds) != 0 {
		t.Fatalf("WorkerCapacity not restored after cancel: %+v", restoredCap)
	}
}

// TestControllerFencesCapacityWhenStopFails proves that when RuntimeStopper
// cannot confirm stop, WorkerCapacity stays debited in PENDING_STOP until a
// subsequent reconciliation confirms RuntimeStopped=true.
func TestControllerFencesCapacityWhenStopFails(t *testing.T) {
	// Set up World testbed and a runtime whose first Stop fails cleanup.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	rt := &blockingRuntime{
		backendID: forge_sandbox.BackendBwrap,
		floor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		started:   make(chan string, 1),
	}
	rt.failStop.Store(true)
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	adm := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, forge_lib_sandbox.NewStopper(reg, nil), time.Minute, time.Hour)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/forge", ClaimID: "claim-stop-fail"}
	capState, err := adm.ClaimWorkerCapacity(ctx, "worker/forge", ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.ObserveWorker(ctx, "worker/forge", ref, capState.OwnerEpoch, 4000, 8<<30, []string{forge_sandbox.BackendBwrap}, nil); err != nil {
		t.Fatal(err)
	}
	adapter := &worldAdmissionAdapter{adm: adm, workerKey: "worker/forge", ref: ref, epoch: capState.OwnerEpoch}
	le := logrus.NewEntry(logrus.New())

	// Start the sandbox and cancel mid-run while Stop fails.
	ctrl := forge_lib_sandbox.NewController(le, nil, &forge_lib_sandbox.Config{
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			Entrypoint:     []string{"/bin/sleep", "30"},
			MilliCpu:       1000,
			MemoryBytes:    1 << 30,
		},
	}, adapter, reg, nil)
	if err := ctrl.InitForgeExecController(ctx, nil, &fakeHandle{execKey: "exec/stop-fail"}); err != nil {
		t.Fatal(err)
	}
	execCtx, cancelExec := context.WithCancel(ctx)
	execDone := make(chan error, 1)
	go func() { execDone <- ctrl.Execute(execCtx) }()
	<-rt.started
	cancelExec()
	<-execDone

	// Capacity must remain debited while stop is unconfirmed.
	fencedCap, err := adm.LookupWorkerCapacityAdmission(ctx, "worker/forge")
	if err != nil {
		t.Fatal(err)
	}
	if fencedCap.MilliCpuReserved != 1000 || fencedCap.MemoryBytesReserved != 1<<30 {
		t.Fatalf("capacity was credited before stop confirmed: %+v", fencedCap)
	}

	// Once cleanup succeeds, pending-stop reconciliation credits capacity back.
	rt.failStop.Store(false)
	if _, err := adm.ReconcilePendingStops(ctx, ref); err != nil {
		t.Fatalf("ReconcilePendingStops failed: %v", err)
	}
	restoredCap, err := adm.LookupWorkerCapacityAdmission(ctx, "worker/forge")
	if err != nil {
		t.Fatal(err)
	}
	if restoredCap.MilliCpuReserved != 0 || restoredCap.MemoryBytesReserved != 0 {
		t.Fatalf("capacity not restored after confirmed stop: %+v", restoredCap)
	}
}

// TestControllerResolvesRootInputCursor proves that forge/lib/sandbox resolves
// Config.RootInput lazily through AccessStorage into StartRequest.RootCursor
// for s4fs-ns without copying to a host temp directory, and releases the cursor
// after grant.Release completes.
func TestControllerResolvesRootInputCursor(t *testing.T) {
	// Create a real UnixFS directory tree in World storage through a stage.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	stage, err := tb.WorldState.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stage.Release)
	var rootRef *bucket.ObjectRef
	err = stage.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		memTree := fstest.MapFS{
			"etc/marker.txt": &fstest.MapFile{Data: []byte("lazy-unixfs-root"), Mode: 0o644},
		}
		if err := unixfs_block.CreateFromFS(ctx, bcs, memTree, timestamp.Now()); err != nil {
			return err
		}
		ref, _, err := btx.Write(ctx, true)
		if err != nil {
			return err
		}
		rootRef = &bucket.ObjectRef{RootRef: ref}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Configure an s4fs-ns test runtime that reads /etc/marker.txt from
	// StartRequest.RootCursor directly.
	var (
		capturedCursor unixfs.FSCursor
		readContent    string
	)
	s4fsRT := &blockingRuntime{
		backendID: forge_sandbox.BackendS4fsNs,
		floor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		onStart: func(runCtx context.Context, req *forge_sandbox.StartRequest) (bool, string, error) {
			if req.RootCursor == nil {
				return false, "", errors.New("RootCursor was nil")
			}
			capturedCursor = req.RootCursor
			h, err := unixfs.NewFSHandle(req.RootCursor)
			if err != nil {
				return false, "", err
			}
			defer h.Release()
			f, _, err := h.LookupPath(runCtx, "etc/marker.txt")
			if err != nil {
				return false, "", err
			}
			defer f.Release()
			buf := make([]byte, 64)
			n, err := f.ReadAt(runCtx, 0, buf)
			if err != nil && !errors.Is(err, io.EOF) {
				return false, "", err
			}
			readContent = string(buf[:n])
			return true, readContent, nil
		},
	}
	reg, err := forge_sandbox.NewRegistry(ctx, s4fsRT)
	if err != nil {
		t.Fatal(err)
	}
	adm := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, forge_lib_sandbox.NewStopper(reg, nil), time.Minute, time.Hour)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/forge", ClaimID: "claim-root-input"}
	capState, err := adm.ClaimWorkerCapacity(ctx, "worker/forge", ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.ObserveWorker(ctx, "worker/forge", ref, capState.OwnerEpoch, 2000, 4<<30, []string{forge_sandbox.BackendS4fsNs}, nil); err != nil {
		t.Fatal(err)
	}
	adapter := &worldAdmissionAdapter{adm: adm, workerKey: "worker/forge", ref: ref, epoch: capState.OwnerEpoch}
	le := logrus.NewEntry(logrus.New())

	// Execute the controller with RootInput="rootfs" and verify lazy cursor read
	// and release after execution completes.
	inputs := forge_target.InputMap{
		"rootfs": forge_target.NewInputValueInline(forge_value.NewValueWithBucketRef("rootfs", rootRef)),
	}
	handle := &fakeHandle{
		execKey:       "exec/s4fs-root-input",
		accessStorage: stage.AccessWorldState,
	}
	ctrl := forge_lib_sandbox.NewController(le, nil, &forge_lib_sandbox.Config{
		RootInput: "rootfs",
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/true"},
			MilliCpu:       500,
			MemoryBytes:    256 << 20,
		},
	}, adapter, reg, nil)
	if err := ctrl.InitForgeExecController(ctx, inputs, handle); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Execute(ctx); err != nil {
		t.Fatalf("Execute(s4fs-ns with RootInput) failed: %v", err)
	}
	if readContent != "lazy-unixfs-root" {
		t.Fatalf("RootCursor content = %q, want %q", readContent, "lazy-unixfs-root")
	}
	if capturedCursor == nil || !capturedCursor.CheckReleased() {
		t.Fatal("expected RootCursor to be released after Execute finished")
	}
}
