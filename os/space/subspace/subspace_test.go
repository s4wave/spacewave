package os_space_subspace_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/world"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_space "github.com/s4wave/spacewave/os/space"
	os_space_subspace "github.com/s4wave/spacewave/os/space/subspace"
	"github.com/sirupsen/logrus"
)

// TestFormatChildSpaceName verifies Space name normalization and fallback.
func TestFormatChildSpaceName(t *testing.T) {
	// Verify valid characters normalize under the prefix and punctuation collapses.
	if got := os_space_subspace.FormatChildSpaceName("os-build", "Run_01/Alpha!", "os-build-run"); got != "os-build-run-01-alpha" {
		t.Fatalf("FormatChildSpaceName = %q, want os-build-run-01-alpha", got)
	}

	// Verify empty or punctuation-only IDs fall back cleanly.
	if got := os_space_subspace.FormatChildSpaceName("os-sources", "///", "os-sources-stage"); got != "os-sources-stage" {
		t.Fatalf("FormatChildSpaceName fallback = %q, want os-sources-stage", got)
	}
}

// TestEffectiveWorkerCapacity checks default fallback and device override values.
func TestEffectiveWorkerCapacity(t *testing.T) {
	// Verify nil or zero device bounds fall back to service defaults.
	cpu, mem := os_space_subspace.EffectiveWorkerCapacity(nil, 4000, 16<<30)
	if cpu != 4000 || mem != 16<<30 {
		t.Fatalf("nil device capacity = (%d, %d), want (4000, %d)", cpu, mem, uint64(16<<30))
	}

	// Verify non-zero device bounds override service defaults independently.
	cpu, mem = os_space_subspace.EffectiveWorkerCapacity(&os_space.ApprovedDevice{MilliCPU: 1500}, 4000, 16<<30)
	if cpu != 1500 || mem != 16<<30 {
		t.Fatalf("partial device capacity = (%d, %d), want (1500, %d)", cpu, mem, uint64(16<<30))
	}
}

// TestOpenChildSpaceRejectsParentTarget verifies OpenChildSpace fails closed
// when asked to open the parent Space itself.
func TestOpenChildSpaceRejectsParentTarget(t *testing.T) {
	// Boot a testbed bus and construct a valid parent Space engine ID.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	parentID := "01k00000000000000000000001"
	parentRef := sobject.NewSharedObjectRef("local", "acc-test", parentID, parentID)

	// Confirm OpenChildSpace refuses targeting parentID with ErrAccessDenied.
	if _, err := os_space_subspace.OpenChildSpace(ctx, tb.Bus, space.SpaceEngineId(parentRef), parentID); !errors.Is(err, os_space_subspace.ErrAccessDenied) {
		t.Fatalf("OpenChildSpace(parentID) error = %v, want ErrAccessDenied", err)
	}
}

// TestStartLocalSandboxWorkerRenewsLease verifies StartLocalSandboxWorker drives
// WorkerAdmission.StartRenewing past multiple real lease renewals and cleans up.
func TestStartLocalSandboxWorkerRenewsLease(t *testing.T) {
	// Boot an isolated child Forge testbed and start a local sandbox Worker with fast renewal.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	workerKey := "worker/subspace-renew-test"
	worker, err := os_space_subspace.StartLocalSandboxWorker(ctx, logrus.NewEntry(logrus.New()), tb.Bus, os_space_subspace.WorkerConfig{
		Role:               "os-build",
		ChildEngine:        tb.Engine,
		ChildEngineID:      tb.EngineID,
		ChildWS:            tb.WorldState,
		ClusterKey:         "forge/cluster/os-build",
		Device:             &os_space.ApprovedDevice{DeviceKey: "device/test", WorkerKey: workerKey},
		Runtime:            &noopBwrapRuntime{},
		DefaultMilliCPU:    2000,
		DefaultMemoryBytes: 4 << 30,
		RenewInterval:      20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("StartLocalSandboxWorker: %v", err)
	}
	defer worker.Stop()

	// Watch the child World's WorkerCapacity record until OwnerLeaseExpiresAt advances twice.
	capKey := forge_runtime.BuildWorkerCapacityObjectKey(workerKey)
	ws := world.NewEngineWorldState(tb.Engine, false)
	initial, err := forge_runtime.LookupWorkerCapacity(ctx, ws, workerKey)
	if err != nil {
		t.Fatalf("LookupWorkerCapacity initial: %v", err)
	}
	lastExpiry := initial.GetOwnerLeaseExpiresAt().AsTime()
	waitCtx, cancelWait := context.WithTimeout(ctx, 5*time.Second)
	defer cancelWait()
	renewals := 0
	for renewals < 2 {
		seen, err := world.GetObjectRoot(waitCtx, ws, capKey)
		if err != nil {
			t.Fatalf("GetObjectRoot: %v", err)
		}
		cur, err := forge_runtime.LookupWorkerCapacity(waitCtx, ws, workerKey)
		if err != nil {
			t.Fatalf("LookupWorkerCapacity: %v", err)
		}
		if exp := cur.GetOwnerLeaseExpiresAt().AsTime(); exp.After(lastExpiry) {
			lastExpiry = exp
			renewals++
			continue
		}
		if err := world.WaitObjectChange(waitCtx, ws, seen); err != nil {
			t.Fatalf("wait for lease renewal #%d: %v", renewals+1, err)
		}
	}

	// Stop the local worker and confirm capacity drains cleanly.
	worker.Stop()
	if _, err := forge_runtime.LookupWorkerCapacity(ctx, ws, workerKey); !errors.Is(err, forge_runtime.ErrWorkerNotObserved) {
		t.Fatalf("capacity after Stop = %v, want ErrWorkerNotObserved", err)
	}
}

// noopBwrapRuntime satisfies forge_sandbox.SandboxRuntime for admission lifecycle tests.
type noopBwrapRuntime struct{}

// Capabilities advertises Bubblewrap process confinement.
func (*noopBwrapRuntime) Capabilities(context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:      forge_sandbox.BackendBwrap,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
	}, nil
}

// Start is unused by the admission renewal lifecycle test.
func (*noopBwrapRuntime) Start(context.Context, *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	return nil, errors.New("unexpected sandbox start")
}

// Stop reports clean runtime termination.
func (*noopBwrapRuntime) Stop(context.Context, string) (*forge_runtime.CleanupReceipt, error) {
	return &forge_runtime.CleanupReceipt{RuntimeStopped: true}, nil
}

// Attach is unsupported by noopBwrapRuntime.
func (*noopBwrapRuntime) Attach(context.Context, string, *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unsupported by noopBwrapRuntime.
func (*noopBwrapRuntime) Snapshot(context.Context, string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unsupported by noopBwrapRuntime.
func (*noopBwrapRuntime) Restore(context.Context, *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports no running instances.
func (*noopBwrapRuntime) Reconcile(context.Context, *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// _ is a type assertion.
var _ forge_sandbox.SandboxRuntime = (*noopBwrapRuntime)(nil)
