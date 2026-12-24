package sandbox_s4fsns

import (
	"context"
	"errors"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/unixfs"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
	os_container "github.com/s4wave/spacewave/os/container"
)

// TestS4fsNsCheckpointSnapshotAndRestore exercises O(1) CoW overlay freeze,
// immutable World SandboxCheckpoint persistence, matching-ABI restore,
// mismatched-ABI fail-closed rejection, DiskOnlyColdBoot, and zero mutation of
// the base checkpoint across sibling restored branches.
func TestS4fsNsCheckpointSnapshotAndRestore(t *testing.T) {
	// Start a real Hydra/World testbed and build a read-only base root cursor.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	bucketTemplate, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatalf("build bucket cursor: %v", err)
	}
	defer bucketTemplate.Release()
	baseCursor := sandboxtest.TarRoot(t, map[string]string{
		"base.txt": "immutable-s4fs-base",
	})
	defer baseCursor.Release()

	// Verify unconfigured Runtime enforces ABI fence before ErrUnsupportedOperation.
	unconfigured := NewRuntime(t.TempDir(), nil)
	unconfigured.hostCheck = nil
	unconfCaps, err := unconfigured.Capabilities(ctx)
	if err != nil || unconfCaps.GetSupportsSnapshotRestore() {
		t.Fatalf("unconfigured Capabilities SupportsSnapshotRestore=%v err=%v, want false", unconfCaps.GetSupportsSnapshotRestore(), err)
	}
	if _, err := unconfigured.Snapshot(ctx, "missing"); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
		t.Fatalf("Snapshot(missing) err=%v, want ErrRuntimeNotFound", err)
	}
	if _, err := unconfigured.Restore(ctx, &forge_sandbox.RestoreRequest{
		ExpectedAbiVersion: "s4fs-ns-v999",
	}); !errors.Is(err, forge_sandbox.ErrAbiMismatch) {
		t.Fatalf("unconfigured Restore(mismatch) err=%v, want ErrAbiMismatch", err)
	}
	if _, err := unconfigured.Restore(ctx, &forge_sandbox.RestoreRequest{
		ExpectedAbiVersion: abiVersion,
	}); !errors.Is(err, forge_sandbox.ErrUnsupportedOperation) {
		t.Fatalf("unconfigured Restore(matching) err=%v, want ErrUnsupportedOperation", err)
	}

	// Construct an s4fs-ns Runtime wired to WorldEngine and BucketTemplate with
	// an injectable execFn that exposes each container's active root cursor.
	rt := NewRuntimeWithConfig(Config{
		MountBaseDir: t.TempDir(),
		CheckpointStore: &checkpoint.Store{
			WorldEngine:    tb.Engine,
			BucketTemplate: bucketTemplate,
		},
	})
	rt.hostCheck = nil
	caps, err := rt.Capabilities(ctx)
	if err != nil || !caps.GetSupportsSnapshotRestore() {
		t.Fatalf("configured Capabilities SupportsSnapshotRestore=%v err=%v, want true", caps.GetSupportsSnapshotRestore(), err)
	}
	startedCursors := make(chan unixfs.FSCursor, 8)
	rt.execFn = func(
		runCtx context.Context,
		_ *os_container.ContainerSpec,
		rootCursor unixfs.FSCursor,
		_ unixfs.FSCursor,
		_ string,
	) (*os_container.ExecResult, error) {
		startedCursors <- rootCursor
		<-runCtx.Done()
		return &os_container.ExecResult{
			ExitCode: 0,
			Cleanup:  os_container.ExecCleanup{RuntimeStopped: true, UnmountedRoot: true},
		}, nil
	}

	// Start the source container, write dirty guest files, and take a Snapshot.
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		Entrypoint:     []string{"/bin/sh"},
		MilliCpu:       250,
		MemoryBytes:    64 << 20,
	}
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:  "s4fs-snap-src",
		RootCursor: baseCursor,
		Spec:       spec,
	}); err != nil {
		t.Fatalf("Start(src): %v", err)
	}
	t.Cleanup(func() { _, _ = rt.Stop(context.Background(), "s4fs-snap-src") })
	srcCursor := <-startedCursors

	sandboxtest.MustWriteFile(t, ctx, srcCursor, "app.log", "s4fs-v1-log")
	sandboxtest.MustWriteFile(t, ctx, srcCursor, "base.txt", "s4fs-overridden-base")

	snap, err := rt.Snapshot(ctx, "s4fs-snap-src")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.BackendID != forge_sandbox.BackendS4fsNs || snap.AbiVersion != abiVersion {
		t.Fatalf("unexpected SnapshotResult backend/abi: %+v", snap)
	}
	if snap.OverlayRootRef == "" || snap.CheckpointKey == "" {
		t.Fatalf("expected non-empty OverlayRootRef and CheckpointKey: %+v", snap)
	}

	// Mutate the source container after Snapshot to verify post-freeze isolation.
	srcInst := rt.mustLookupInstance(t, "s4fs-snap-src")
	sandboxtest.MustWriteFile(t, ctx, srcInst.overlay.Cursor(), "app.log", "mutated-after-freeze")
	sandboxtest.MustWriteFile(t, ctx, srcInst.overlay.Cursor(), "post-freeze.txt", "only-after-freeze")

	// Verify Restore fails closed with ErrAbiMismatch on mismatched ABI.
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		CheckpointKey:      snap.CheckpointKey,
		ExpectedAbiVersion: "s4fs-ns-v999",
		Start: &forge_sandbox.StartRequest{
			RuntimeID:  "s4fs-abi-bad-req",
			RootCursor: baseCursor,
			Spec:       spec,
		},
	}); !errors.Is(err, forge_sandbox.ErrAbiMismatch) {
		t.Fatalf("Restore(bad ExpectedAbiVersion) err=%v, want ErrAbiMismatch", err)
	}
	loadedCP, err := checkpoint.LoadCheckpoint(ctx, tb.Engine, snap.CheckpointKey)
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	mismatchedKey := checkpoint.BuildObjectKey("s4fs-mismatch-abi")
	mismatchedCP := &checkpoint.SandboxCheckpoint{
		BackendId:         forge_sandbox.BackendS4fsNs,
		BackendAbiVersion: "s4fs-ns-v0-old",
		OverlayRootRef:    loadedCP.GetOverlayRootRef().Clone(),
		CreatedAt:         timestamp.New(time.Now().UTC()),
	}
	if err := checkpoint.SaveCheckpoint(ctx, tb.Engine, mismatchedKey, mismatchedCP); err != nil {
		t.Fatalf("SaveCheckpoint(mismatched): %v", err)
	}
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		CheckpointKey: mismatchedKey,
		Start: &forge_sandbox.StartRequest{
			RuntimeID:  "s4fs-abi-bad-cp",
			RootCursor: baseCursor,
			Spec:       spec,
		},
	}); !errors.Is(err, forge_sandbox.ErrAbiMismatch) {
		t.Fatalf("Restore(mismatched stored ABI) err=%v, want ErrAbiMismatch", err)
	}

	// Restore branch 1 with matching ABI, verify snapshotted files, and mutate it.
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		CheckpointKey:      snap.CheckpointKey,
		ExpectedAbiVersion: abiVersion,
		Start: &forge_sandbox.StartRequest{
			RuntimeID:  "s4fs-branch-1",
			RootCursor: baseCursor,
			Spec:       spec,
		},
	}); err != nil {
		t.Fatalf("Restore(branch 1): %v", err)
	}
	t.Cleanup(func() { _, _ = rt.Stop(context.Background(), "s4fs-branch-1") })
	branch1Cursor := <-startedCursors

	if got := sandboxtest.MustReadFile(t, ctx, branch1Cursor, "app.log"); got != "s4fs-v1-log" {
		t.Fatalf("branch 1 app.log = %q, want %q", got, "s4fs-v1-log")
	}
	if got := sandboxtest.MustReadFile(t, ctx, branch1Cursor, "base.txt"); got != "s4fs-overridden-base" {
		t.Fatalf("branch 1 base.txt = %q, want %q", got, "s4fs-overridden-base")
	}
	if _, err := sandboxtest.ReadFile(ctx, branch1Cursor, "post-freeze.txt"); err == nil {
		t.Fatal("branch 1 unexpectedly saw post-freeze.txt")
	}
	sandboxtest.MustWriteFile(t, ctx, branch1Cursor, "app.log", "branch-1-mutated")
	sandboxtest.MustWriteFile(t, ctx, branch1Cursor, "branch1-only.txt", "exclusive")

	// Restore branch 2 via DiskOnlyColdBoot across the mismatched ABI checkpoint
	// and confirm zero mutation of the immutable base checkpoint.
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		CheckpointKey:      mismatchedKey,
		ExpectedAbiVersion: "s4fs-ns-v0-old",
		DiskOnlyColdBoot:   true,
		Start: &forge_sandbox.StartRequest{
			RuntimeID:  "s4fs-branch-2",
			RootCursor: baseCursor,
			Spec:       spec,
		},
	}); err != nil {
		t.Fatalf("Restore(branch 2 cold boot): %v", err)
	}
	t.Cleanup(func() { _, _ = rt.Stop(context.Background(), "s4fs-branch-2") })
	branch2Cursor := <-startedCursors

	if got := sandboxtest.MustReadFile(t, ctx, branch2Cursor, "app.log"); got != "s4fs-v1-log" {
		t.Fatalf("branch 2 app.log = %q, want %q (base checkpoint mutated)", got, "s4fs-v1-log")
	}
	if _, err := sandboxtest.ReadFile(ctx, branch2Cursor, "branch1-only.txt"); err == nil {
		t.Fatal("base checkpoint polluted by branch 1")
	}
}

// mustLookupInstance fetches a tracked runtime instance for overlay assertions.
func (r *Runtime) mustLookupInstance(t *testing.T, runtimeID string) *instance {
	t.Helper()
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if !ok {
		t.Fatalf("instance %q not found", runtimeID)
	}
	return inst
}
