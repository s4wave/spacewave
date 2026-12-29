package os_space_subspace

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	cluster_controller "github.com/s4wave/spacewave/forge/cluster/controller"
	exec_controller "github.com/s4wave/spacewave/forge/execution/controller"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	pass_controller "github.com/s4wave/spacewave/forge/pass/controller"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	task_controller "github.com/s4wave/spacewave/forge/task/controller"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_worker_runtime "github.com/s4wave/spacewave/forge/worker/runtime"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	os_space "github.com/s4wave/spacewave/os/space"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/sirupsen/logrus"
)

// childWorkerCloseTimeout bounds WorkerAdmission.Close drain during sub-Space
// teardown so an already-closed RefCountEngine never stalls exit.
const childWorkerCloseTimeout = 2 * time.Second

// LocalSandboxWorker holds a running disposable child Space Forge Worker stack.
type LocalSandboxWorker struct {
	// WorkerPeerID is the base58 peer ID of the ephemeral Worker peer.
	WorkerPeerID string
	// Admission owns the Worker's durable capacity claim and lease renewal.
	Admission *forge_worker_runtime.WorkerAdmission
	// WorkerLostCh closes if WorkerController exits unexpectedly before Stop runs.
	WorkerLostCh <-chan struct{}
	// Stop tears down WorkerController, drains capacity, stops renewal, and cancels the child bus.
	Stop func()
}

// StartLocalSandboxWorker attaches Forge World ops, a Cluster, a Worker, and a
// Bubblewrap-isolated forge/lib/sandbox controller stack to cfg.ChildEngine on
// a dedicated per-run ControllerBus. It fails closed when cfg.Runtime is nil.
func StartLocalSandboxWorker(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	cfg WorkerConfig,
) (*LocalSandboxWorker, error) {
	// Require bus, child engine, approved device, and a real bwrap SandboxRuntime.
	if b == nil || cfg.ChildEngine == nil || cfg.ChildWS == nil {
		return nil, errors.Wrap(ErrUnavailable, "bus, child engine, and world state are required")
	}
	if cfg.Runtime == nil {
		return nil, errors.Wrap(ErrAccessDenied, "bwrap sandbox runtime is required")
	}
	if cfg.Device == nil || strings.TrimSpace(cfg.Device.WorkerKey) == "" {
		return nil, errors.Wrap(ErrDeviceNotApproved, "approved device with forge worker is required")
	}
	if le == nil {
		le = logrus.NewEntry(logrus.New())
	}

	// Track cleanup callbacks in reverse startup order so partial failures clean up.
	var cleanups []func()
	rollback := func() {
		for _, cleanup := range slices.Backward(cleanups) {
			cleanup()
		}
	}

	// Create a dedicated per-run ControllerBus so Forge factories, WorkerAdmission,
	// and LookupWorldEngine never collide on the shared host bus.
	runBusCtx, cancelRunBus := context.WithCancel(ctx)
	runBus, sr, err := cbc.NewCoreBus(runBusCtx, le)
	if err != nil {
		cancelRunBus()
		return nil, errors.Wrap(err, "create isolated child run bus")
	}
	cleanups = append(cleanups, cancelRunBus)

	// Lend ONLY this disposable child WorldEngine and attach Forge World ops on runBus.
	engRel, err := runBus.AddController(runBusCtx, world.NewEngineController(cfg.ChildEngineID, cfg.ChildEngine), nil)
	if err != nil {
		rollback()
		return nil, errors.Wrap(err, "lend child world engine to run bus")
	}
	cleanups = append(cleanups, engRel)
	opCtrl := world.NewLookupOpController(
		"forge-ops-"+cfg.Role+"-"+cfg.ChildEngineID,
		cfg.ChildEngineID,
		world.NewSchema(forge_world.Types).LookupOp,
	)
	opRel, err := runBus.AddController(runBusCtx, opCtrl, nil)
	if err != nil {
		rollback()
		return nil, errors.Wrap(err, "add child space forge ops controller")
	}
	cleanups = append(cleanups, opRel)

	// Seed the ephemeral Worker peer, Forge Cluster, and Forge Worker objects.
	workerPeer, peerRel, err := SeedChildClusterAndWorker(
		runBusCtx,
		le,
		runBus,
		cfg.ChildWS,
		cfg.ClusterKey,
		cfg.Device.WorkerKey,
		cfg.Role,
		cfg.Sender,
	)
	if err != nil {
		rollback()
		return nil, err
	}
	cleanups = append(cleanups, peerRel)

	// Initialize the sandbox registry and WorkerAdmission with managed lease renewal.
	reg, err := forge_sandbox.NewRegistry(runBusCtx, cfg.Runtime)
	if err != nil {
		rollback()
		return nil, errors.Wrap(err, "create sandbox registry")
	}
	workerAdm, stopRenew, err := StartChildWorkerAdmission(runBusCtx, le, cfg, workerPeer.GetPeerID(), reg)
	if err != nil {
		rollback()
		return nil, err
	}
	cleanups = append(cleanups, stopRenew)
	cleanups = append(cleanups, func() {
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), childWorkerCloseTimeout)
		defer cancelStop()
		if closeErr := workerAdm.Close(stopCtx); closeErr != nil {
			le.WithError(closeErr).Warn("drain child worker capacity on exit")
		}
	})

	// Register Forge and sandbox controller factories strictly on runBus.
	sr.AddFactory(cluster_controller.NewFactory(runBus))
	sr.AddFactory(task_controller.NewFactory(runBus))
	sr.AddFactory(pass_controller.NewFactory(runBus))
	sr.AddFactory(exec_controller.NewFactory(runBus))
	sr.AddFactory(forge_lib_sandbox.NewWorkerFactory(runBus, workerAdm.SandboxAdmission(), reg, cfg.Consent))

	// Prepare the worker-loss notification channel and shutdown guard.
	workerLostCh := make(chan struct{})
	var closeLostOnce sync.Once
	var shuttingDown sync.Mutex
	isStopping := false

	// Start the live Forge WorkerController and signal workerLostCh on unexpected exit.
	workerCfg := worker_controller.NewConfig(cfg.ChildEngineID, cfg.Device.WorkerKey, workerPeer.GetPeerID(), true)
	workerCtrl := worker_controller.NewController(le, runBus, workerCfg)
	workerRel, err := runBus.AddController(runBusCtx, workerCtrl, func(_ error) {
		shuttingDown.Lock()
		stopping := isStopping
		shuttingDown.Unlock()
		if !stopping {
			closeLostOnce.Do(func() { close(workerLostCh) })
		}
	})
	if err != nil {
		rollback()
		return nil, errors.Wrap(err, "start child forge worker controller")
	}
	cleanups = append(cleanups, workerRel)

	// Return an idempotent Stop function that marks intentional shutdown before rollback.
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			shuttingDown.Lock()
			isStopping = true
			shuttingDown.Unlock()
			rollback()
		})
	}
	return &LocalSandboxWorker{
		WorkerPeerID: workerPeer.GetPeerID().String(),
		Admission:    workerAdm,
		WorkerLostCh: workerLostCh,
		Stop:         stop,
	}, nil
}

// StartChildWorkerAdmission constructs a forge_worker_runtime.WorkerAdmission,
// applies the approved Device's bounded capacity declaration, and starts its
// owned lease renewal loop until the returned stop callback runs.
func StartChildWorkerAdmission(
	ctx context.Context,
	le *logrus.Entry,
	cfg WorkerConfig,
	workerPeerID peer.ID,
	reg *forge_sandbox.Registry,
) (*forge_worker_runtime.WorkerAdmission, func(), error) {
	// Construct WorkerAdmission bound to this child Worker peer and bwrap stopper.
	milliCPU, memBytes := EffectiveWorkerCapacity(cfg.Device, cfg.DefaultMilliCPU, cfg.DefaultMemoryBytes)
	workerAdm := forge_worker_runtime.NewWorkerAdmission(
		cfg.ChildEngine,
		cfg.Device.WorkerKey,
		workerPeerID,
		cfg.Role+"-"+cfg.ChildEngineID,
		forge_lib_sandbox.NewStopper(reg, nil),
	)
	if cfg.RenewInterval > 0 {
		workerAdm.SetRenewInterval(cfg.RenewInterval)
	}
	decl := &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: cfg.Device.WorkerKey,
		MilliCpu:        milliCPU,
		MemoryBytes:     memBytes,
		Backends:        []string{forge_sandbox.BackendBwrap},
	}

	// Apply the bounded declaration before starting lease renewal.
	if err := workerAdm.ApplyDeclaration(ctx, cfg.Device.DeviceKey, decl); err != nil {
		return nil, nil, errors.Wrap(err, "apply child worker admission declaration")
	}

	// Start WorkerAdmission's own periodic lease renewal loop.
	stopRenew := workerAdm.StartRenewing(ctx, func(err error) {
		if le != nil {
			le.WithError(err).Warn("renew child worker admission lease")
		}
	})
	return workerAdm, stopRenew, nil
}

// SeedChildClusterAndWorker creates an ephemeral Worker peer controller and
// seeds the Forge Cluster and Worker objects inside childWS.
func SeedChildClusterAndWorker(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	childWS world.WorldState,
	clusterKey string,
	workerKey string,
	role string,
	sender peer.ID,
) (peer.Peer, func(), error) {
	// Generate an ephemeral Worker peer identity and attach its peer controller.
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "generate child worker peer")
	}
	kp, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "create child worker keypair")
	}
	peerRel, err := b.AddController(ctx, peer_controller.NewController(le, workerPeer), nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "add child worker peer controller")
	}

	// Create the Cluster and Worker World objects and assign the Worker to the Cluster.
	if sender == "" {
		sender = workerPeer.GetPeerID()
	}
	if _, _, err := forge_cluster.CreateCluster(ctx, childWS, clusterKey, role, workerPeer.GetPeerID(), sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "create child forge cluster")
	}
	if _, _, err := forge_worker.CreateWorker(ctx, childWS, workerKey, role+"-worker", []*identity.Keypair{kp}, sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "create child forge worker")
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, childWS, clusterKey, workerKey, sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "assign child worker to cluster")
	}
	return workerPeer, peerRel, nil
}

// EffectiveWorkerCapacity returns the bounded CPU and memory capacity for
// device, substituting defaultMilliCPU and defaultMemoryBytes when either
// field is zero.
func EffectiveWorkerCapacity(device *os_space.ApprovedDevice, defaultMilliCPU, defaultMemoryBytes uint64) (uint64, uint64) {
	milliCPU := defaultMilliCPU
	memBytes := defaultMemoryBytes
	if device != nil {
		if device.MilliCPU > 0 {
			milliCPU = device.MilliCPU
		}
		if device.MemoryBytes > 0 {
			memBytes = device.MemoryBytes
		}
	}
	return milliCPU, memBytes
}
