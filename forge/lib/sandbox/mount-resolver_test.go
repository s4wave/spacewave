package forge_lib_sandbox_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/sirupsen/logrus"
)

// fakeMountResolver returns fixed mounts or an error.
type fakeMountResolver struct {
	// mounts is what every spec resolves to.
	mounts *forge_sandbox.ResolvedMounts
	// err is returned instead when set.
	err error
}

// ResolveMounts returns the fixed result.
func (r *fakeMountResolver) ResolveMounts(context.Context, *forge_sandbox.SandboxSpec) (*forge_sandbox.ResolvedMounts, error) {
	return r.mounts, r.err
}

// TestControllerUsesResolvedMounts checks that a sandbox Task runs with the root,
// mounts and caches its Worker resolves, holds them until the runtime stopped,
// and starts nothing when the Worker refuses them.
func TestControllerUsesResolvedMounts(t *testing.T) {
	// Resolve a root, a mount and a cache.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cursor := func() unixfs.FSCursor {
		cur, err := unixfs_iofs.NewFSCursor(fstest.MapFS{})
		if err != nil {
			t.Fatal(err)
		}
		return cur
	}
	root, work := cursor(), cursor()
	resolver := &fakeMountResolver{mounts: &forge_sandbox.ResolvedMounts{
		Root:      root,
		Cursors:   map[string]unixfs.FSCursor{"/work": work},
		CacheDirs: map[string]string{"/cache/go-build": "/host/go-build"},
	}}

	// Record what the runtime receives.
	starts := 0
	rt := &blockingRuntime{
		backendID: forge_sandbox.BackendS4fsNs,
		floor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		onStart: func(_ context.Context, req *forge_sandbox.StartRequest) (bool, string, error) {
			starts++
			if req.RootCursor != root || req.MountCursors["/work"] != work || req.CacheDirs["/cache/go-build"] != "/host/go-build" {
				t.Errorf("start request = %+v", req)
			}
			if root.CheckReleased() || work.CheckReleased() {
				t.Error("a cursor was released before the sandbox ran")
			}
			return true, "", nil
		},
	}
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}

	// Run Tasks through the factory a Worker registers.
	tb := world_testbed.MustDefault(t, ctx)
	adm := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, forge_lib_sandbox.NewStopper(reg, nil), time.Minute, time.Hour)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/forge", ClaimID: "claim-mounts"}
	capState, err := adm.ClaimWorkerCapacity(ctx, "worker/forge", ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.ObserveWorker(ctx, "worker/forge", ref, capState.OwnerEpoch, 2000, 4<<30, []string{forge_sandbox.BackendS4fsNs}, nil); err != nil {
		t.Fatal(err)
	}
	factory := forge_lib_sandbox.NewWorkerFactory(tb.Bus, &worldAdmissionAdapter{adm: adm, workerKey: "worker/forge", ref: ref, epoch: capState.OwnerEpoch}, reg, nil)
	factory.SetMountResolver(resolver)
	execute := func(key string) error {
		// Construct and run one Task.
		ctrl, err := factory.Construct(ctx, &forge_lib_sandbox.Config{Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/true"},
			MilliCpu:       500,
			MemoryBytes:    256 << 20,
		}}, controller.ConstructOpts{Logger: logrus.NewEntry(logrus.New())})
		if err != nil {
			return err
		}
		exec := ctrl.(forge_target.ExecController)
		if err := exec.InitForgeExecController(ctx, nil, &fakeHandle{execKey: key}); err != nil {
			return err
		}
		return exec.Execute(ctx)
	}
	if err := execute("exec/resolved"); err != nil {
		t.Fatal(err)
	}
	if starts != 1 || !root.CheckReleased() || !work.CheckReleased() {
		t.Errorf("starts = %d, root released = %v, mount released = %v", starts, root.CheckReleased(), work.CheckReleased())
	}

	// Refuse to run without the mounts.
	resolver.mounts, resolver.err = nil, forge_sandbox.ErrPolicyDenied
	if err := execute("exec/refused"); !errors.Is(err, forge_sandbox.ErrPolicyDenied) || starts != 1 {
		t.Errorf("refused execute = %v, starts = %d", err, starts)
	}
}
