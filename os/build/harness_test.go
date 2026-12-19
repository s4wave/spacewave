package os_build_test

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	os_build "github.com/s4wave/spacewave/os/build"
)

// harnessOptions customizes one isolated parent/child Space Forge testbed.
type harnessOptions struct {
	// runtime supplies the SandboxRuntime registered on the Worker (nil = no backends).
	runtime forge_sandbox.SandboxRuntime
	// consent supplies optional PolicyConsent enforcement on the Worker.
	consent forge_sandbox.PolicyConsent
	// policy overrides the default ChildSpacePolicy when non-nil.
	policy *os_build.ChildSpacePolicy
	// workerLostCh optionally signals unexpected Worker loss to the Runner.
	workerLostCh <-chan struct{}
}

// buildHarness owns separate parent and child Spaces plus a real Forge Worker,
// Cluster, and forge/lib/sandbox controller stack inside the child Space.
type buildHarness struct {
	// t is the owning test handle.
	t *testing.T
	// ctx is the test lifecycle context.
	ctx context.Context
	// parentTB is the parent Space World testbed holding workspace inputs.
	parentTB *forge_testbed.Testbed
	// childTB is the isolated child Space World testbed running Forge Jobs.
	childTB *forge_testbed.Testbed
	// child is the ChildSpace grant boundary wrapping childTB.
	child *os_build.ChildSpace
	// runner executes build Plans inside child.
	runner *os_build.Runner
	// clusterKey is the Forge Cluster object key inside childTB.
	clusterKey string
	// workerKey is the Forge Worker object key inside childTB.
	workerKey string
	// stopWorker stops the Worker controller to simulate Worker loss.
	stopWorker func()
}

// newBuildHarness constructs isolated parent and child Spaces and boots a live
// Forge Worker + Cluster + sandbox ExecController in the child Space.
func newBuildHarness(t *testing.T, opts harnessOptions) *buildHarness {
	// Create two distinct Forge World testbeds: parent Space and child Space.
	t.Helper()
	ctx := t.Context()
	parentTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(parentTB.Release)
	childTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(childTB.Release)

	// Attach Forge World operation handlers to the child Space bus.
	opc := world.NewLookupOpController(
		"forge-ops-child",
		childTB.EngineID,
		world.NewSchema(forge_world.Types).LookupOp,
	)
	relOp, err := childTB.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relOp)

	// Build the Worker sandbox registry, admission ledger, and ExecController factory.
	var runtimes []forge_sandbox.SandboxRuntime
	if opts.runtime != nil {
		runtimes = append(runtimes, opts.runtime)
	}
	reg, err := forge_sandbox.NewRegistry(ctx, runtimes...)
	if err != nil {
		t.Fatal(err)
	}
	adm := forge_runtime.NewWorldRuntimeAdmission(
		childTB.Engine,
		forge_lib_sandbox.NewStopper(reg, nil),
		time.Minute,
		time.Hour,
	)
	workerKey := "worker/os-build-1"
	claimRef := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/os-build", ClaimID: "claim-os-build"}
	capState, err := adm.ClaimWorkerCapacity(ctx, workerKey, claimRef)
	if err != nil {
		t.Fatal(err)
	}
	backends := []string{forge_sandbox.BackendBwrap}
	if opts.runtime == nil {
		backends = []string{"docker"}
	}
	if _, err := adm.ObserveWorker(ctx, workerKey, claimRef, capState.OwnerEpoch, 4000, 8<<30, backends, nil); err != nil {
		t.Fatal(err)
	}
	adapter := &testAdmissionAdapter{adm: adm, workerKey: workerKey, ref: claimRef, epoch: capState.OwnerEpoch}
	childTB.StaticResolver.AddFactory(forge_lib_sandbox.NewWorkerFactory(childTB.Bus, adapter, reg, opts.consent))

	// Create the Worker peer, Cluster, and Worker objects in the child Space.
	sender := childTB.Volume.GetPeerID()
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	kp, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	peerRel, err := childTB.Bus.AddController(ctx, peer_controller.NewController(childTB.Logger, workerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peerRel)
	clusterKey := "forge/cluster/os-build"
	if _, _, err := forge_cluster.CreateCluster(ctx, childTB.WorldState, clusterKey, "os-build", workerPeer.GetPeerID(), sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, childTB.WorldState, workerKey, "os-build-worker", []*identity.Keypair{kp}, sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, childTB.WorldState, clusterKey, workerKey, sender); err != nil {
		t.Fatal(err)
	}

	// Start the live WorkerController inside the child Space.
	workerCfg := worker_controller.NewConfig(childTB.EngineID, workerKey, workerPeer.GetPeerID(), true)
	_, workerRef, err := worker_controller.StartControllerWithConfig(ctx, childTB.Bus, workerCfg)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	stopWorker := func() {
		if !stopped {
			stopped = true
			workerRef.Release()
		}
	}
	t.Cleanup(stopWorker)

	// Construct the ChildSpace boundary and build Runner.
	policy := opts.policy
	if policy == nil {
		policy = &os_build.ChildSpacePolicy{
			ChildSpaceID:        "child-space-fixture-os-build",
			ParentSpaceID:       "01testfixtureosbuild000001",
			ReadInputs:          map[string]struct{}{"os/fixture/src": {}, "os/fixture/cfg": {}},
			WriteOutputPrefixes: []string{"forge/job/os-"},
			AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
			PromoteTargets:      map[string]struct{}{"os/artifacts/qemu-x64": {}},
		}
	}
	child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, sender)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := os_build.NewRunner(childTB.Logger, child, clusterKey, nil, opts.workerLostCh)
	if err != nil {
		t.Fatal(err)
	}
	return &buildHarness{
		t:          t,
		ctx:        ctx,
		parentTB:   parentTB,
		childTB:    childTB,
		child:      child,
		runner:     runner,
		clusterKey: clusterKey,
		workerKey:  workerKey,
		stopWorker: stopWorker,
	}
}
