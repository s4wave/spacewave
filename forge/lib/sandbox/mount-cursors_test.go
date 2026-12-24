package forge_lib_sandbox_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_reconciler "github.com/s4wave/spacewave/sdk/sandbox/reconciler"
	"github.com/sirupsen/logrus"
)

// resolvingAdmission is a capacity ledger whose Worker can read the Space.
type resolvingAdmission struct {
	*worldAdmissionAdapter
	// ws holds the Space's UnixFS objects.
	ws world.WorldState
}

// ResolveCursors opens the trees spec names, as the production Worker does.
func (a *resolvingAdmission) ResolveCursors(ctx context.Context, spec *forge_sandbox.SandboxSpec) (unixfs.FSCursor, map[string]unixfs.FSCursor, func(), error) {
	resolved, err := sandbox_reconciler.NewMountResolver(logrus.NewEntry(logrus.New()), a.ws, "").ResolveMounts(ctx, spec)
	if err != nil {
		return nil, nil, nil, err
	}
	return resolved.Root, resolved.Cursors, resolved.Release, nil
}

// TestControllerResolvesMountCursors checks that a Forge run hands its backend the
// Space trees its spec mounts and the directories the Worker staged, and that a
// missing tree fails the run before a backend starts.
func TestControllerResolvesMountCursors(t *testing.T) {
	// Store an app build in the Space.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	now := time.Now()
	if _, _, err := unixfs_world.FsInit(ctx, tb.WorldState, "", "fs/build", unixfs_world.FSType_FSType_FS_NODE, nil, false, now); err != nil {
		t.Fatal(err)
	}
	const build = "console.log('build')"
	obj, err := world.MustGetObject(ctx, tb.WorldState, "fs/build")
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)
	if _, _, err := unixfs_world.FsMknodWithContent(ctx, tb.WorldState, obj, "", unixfs_world.FSType_FSType_FS_NODE,
		[]string{"main.js"}, unixfs.NewFSCursorNodeType_File(), int64(len(build)), strings.NewReader(build), 0o644, now); err != nil {
		t.Fatal(err)
	}

	// Run a backend that reads the mounted build and records its request.
	var got *forge_sandbox.StartRequest
	var content string
	rt := &blockingRuntime{
		backendID: forge_sandbox.BackendS4fsNs,
		floor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		onStart: func(ctx context.Context, req *forge_sandbox.StartRequest) (bool, string, error) {
			got = req
			cursor := req.MountCursors["/app"]
			if cursor == nil {
				return false, "", errors.New("the spec's mount has no tree")
			}
			root, err := unixfs.NewFSHandle(cursor)
			if err != nil {
				return false, "", err
			}
			defer root.Release()
			file, err := root.Lookup(ctx, "main.js")
			if err != nil {
				return false, "", err
			}
			defer file.Release()
			data := make([]byte, len(build))
			n, err := file.ReadAt(ctx, 0, data)
			content = string(data[:n])
			return true, "", err
		},
	}
	registry, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	ledger := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, forge_lib_sandbox.NewStopper(registry, nil), time.Minute, time.Hour)
	claim := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/forge", ClaimID: "claim"}
	capacity, err := ledger.ClaimWorkerCapacity(ctx, "worker/forge", claim)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.ObserveWorker(ctx, "worker/forge", claim, capacity.OwnerEpoch, 2000, 4<<30, []string{forge_sandbox.BackendS4fsNs}, nil); err != nil {
		t.Fatal(err)
	}
	run := func(execKey, source string) error {
		t.Helper()
		admission := &resolvingAdmission{
			worldAdmissionAdapter: &worldAdmissionAdapter{adm: ledger, workerKey: "worker/forge", ref: claim, epoch: capacity.OwnerEpoch},
			ws:                    tb.WorldState,
		}
		ctrl := forge_lib_sandbox.NewController(logrus.NewEntry(logrus.New()), nil, &forge_lib_sandbox.Config{
			OutputDir:   "/out",
			OutputTrees: []string{"report"},
			Spec: &forge_sandbox.SandboxSpec{
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
				Entrypoint:     []string{"/bin/true"},
				MilliCpu:       500,
				MemoryBytes:    256 << 20,
				Mounts: []*forge_sandbox.Mount{
					{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: source, Target: "/app", ReadOnly: true},
				},
			},
		}, admission, registry, nil)
		if err := ctrl.InitForgeExecController(ctx, nil, &fakeHandle{execKey: execKey, accessStorage: tb.WorldState.AccessWorldState}); err != nil {
			t.Fatal(err)
		}
		return ctrl.Execute(ctx)
	}

	// The run may fail later for its missing output, but the backend read the build.
	_ = run("exec/mounts", "fs/build")
	if got == nil || content != build {
		t.Fatalf("backend read %q, want the build", content)
	}
	if !got.MountCursors["/app"].CheckReleased() {
		t.Fatal("the mounted tree is still open after the run")
	}

	// Each directory the Worker staged is named as such, so an allowlist can admit it.
	mounts := got.MountedSpec().GetMounts()
	if len(mounts) != 2 || mounts[1].GetKind() != forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND {
		t.Fatalf("mounts = %v, want the build and the output directory", mounts)
	}
	if len(got.StagedRoots) != 1 || filepath.Clean(mounts[1].GetSource()) != got.StagedRoots[0] {
		t.Fatalf("staged roots = %v, want %s", got.StagedRoots, mounts[1].GetSource())
	}

	// A missing tree starts nothing and reserves nothing.
	got = nil
	if err := run("exec/missing", "fs/missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Execute with a missing tree = %v, want not found", err)
	}
	if got != nil {
		t.Fatal("a backend started without its mount")
	}
	if _, err := ledger.LookupReservation(ctx, forge_runtime.BuildReservationObjectKey("exec/missing")); !errors.Is(err, forge_runtime.ErrReservationNotFound) {
		t.Fatalf("reservation of the refused run = %v, want none", err)
	}
}
