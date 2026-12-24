package os_build_service

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	cluster_controller "github.com/s4wave/spacewave/forge/cluster/controller"
	exec_controller "github.com/s4wave/spacewave/forge/execution/controller"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	pass_controller "github.com/s4wave/spacewave/forge/pass/controller"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	task_controller "github.com/s4wave/spacewave/forge/task/controller"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	os_build "github.com/s4wave/spacewave/os/build"
	os_space "github.com/s4wave/spacewave/os/space"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_forge_world "github.com/s4wave/spacewave/sdk/forge/world"
	"github.com/sirupsen/logrus"
)

const (
	// defaultClusterKey names the Forge Cluster created inside each isolated run sub-Space.
	defaultClusterKey = "forge/cluster/os-build"
	// defaultWorkerMilliCPU is the fallback Worker CPU envelope when Device leaves it zero.
	defaultWorkerMilliCPU = 4000
	// defaultWorkerMemoryBytes is the fallback Worker memory envelope (16 GiB).
	defaultWorkerMemoryBytes = 16 << 30
	// childWorkerCloseTimeout bounds WorkerAdmission.Close drain during sub-Space
	// teardown so an already-closed RefCountEngine never stalls process exit.
	childWorkerCloseTimeout = 2 * time.Second
)

// SpacewaveSubSpaceProvisioner creates and mounts real Spacewave sub-Spaces
// using ProviderAccount.CreateSharedObject and space.ExMountSpaceSoBody, then
// attaches a real Forge Worker + Cluster + Bubblewrap sandbox controller stack.
type SpacewaveSubSpaceProvisioner struct {
	// le records sub-Space lifecycle events.
	le *logrus.Entry
	// b is the ControllerBus hosting providers, Spaces, and Forge controllers.
	b bus.Bus
	// parentEngineID identifies the parent Space's provider, account, and ID.
	parentEngineID string
	// runtime executes Bubblewrap-isolated Forge Sandbox Tasks on this host.
	runtime forge_sandbox.SandboxRuntime
	// consent enforces local DevicePolicy consent for Bubblewrap execution.
	consent forge_sandbox.PolicyConsent
}

// NewSpacewaveSubSpaceProvisioner constructs a production SubSpaceProvisioner
// backed by real Spacewave ProviderAccount and space.ExMountSpaceSoBody APIs.
func NewSpacewaveSubSpaceProvisioner(
	le *logrus.Entry,
	b bus.Bus,
	parentEngineID string,
	runtime forge_sandbox.SandboxRuntime,
	consent forge_sandbox.PolicyConsent,
) *SpacewaveSubSpaceProvisioner {
	if le == nil {
		le = logrus.NewEntry(logrus.New())
	}
	return &SpacewaveSubSpaceProvisioner{
		le:             le,
		b:              b,
		parentEngineID: strings.TrimSpace(parentEngineID),
		runtime:        runtime,
		consent:        consent,
	}
}

// CreateRunSpace creates a new isolated Space via the parent Space's
// ProviderAccount, mounts it via space.ExMountSpaceSoBody, and attaches a real
// Forge Cluster + Worker + Bubblewrap sandbox controller inside it.
func (p *SpacewaveSubSpaceProvisioner) CreateRunSpace(
	ctx context.Context,
	req CreateRunSpaceRequest,
) (*IsolatedRunSpace, error) {
	// Extract the parent Space's provider and account identifiers from parentEngineID.
	if p == nil || p.b == nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, "controller bus is required")
	}
	parentRef, ok := space.SharedObjectRefFromEngineId(p.parentEngineID)
	if !ok {
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "invalid parent space engine id %q", p.parentEngineID)
	}
	provID := parentRef.GetProviderResourceRef().GetProviderId()
	accID := parentRef.GetProviderResourceRef().GetProviderAccountId()

	// Resolve the ProviderAccount and its SharedObject feature on the bus.
	provAcc, accRef, err := provider.ExAccessProviderAccount(ctx, p.b, provID, accID, false, nil)
	if err != nil {
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "access provider account %s/%s: %v", provID, accID, err)
	}
	if provAcc == nil {
		if accRef != nil {
			accRef.Release()
		}
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "provider account %s/%s not found", provID, accID)
	}
	defer accRef.Release()
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "resolve shared object feature: %v", err)
	}

	// Create a new isolated Space SharedObject with a fresh ULID and valid name.
	childSpaceID := ulid.NewULID()
	meta, err := space.NewSharedObjectMeta(formatRunSpaceName(req.RunID))
	if err != nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, err.Error())
	}
	childRef, err := soFeature.CreateSharedObject(ctx, childSpaceID, meta, sobject.OwnerTypeAccount, accID)
	if err != nil {
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "create run sub-space: %v", err)
	}

	// Derive a long-lived lifecycle context for the mounted sub-Space and Forge Worker.
	baseLifecycle := req.LifecycleCtx
	if baseLifecycle == nil {
		baseLifecycle = context.WithoutCancel(ctx)
	}
	runCtx, runCancel := context.WithCancel(baseLifecycle)

	// Mount the newly created Space so its isolated WorldEngine stays live across RPCs.
	mounted, mountRef, err := space.ExMountSpaceSoBody(runCtx, p.b, childRef, false, nil)
	if err != nil {
		runCancel()
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "mount run sub-space %s: %v", childSpaceID, err)
	}
	body := mounted.GetSharedObjectBody()
	if body == nil || body.GetWorldEngine() == nil {
		mountRef.Release()
		runCancel()
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "mounted run sub-space %s has no world engine", childSpaceID)
	}

	// Build the isolated WorldState, cluster key, and writer peer identity.
	childEngine := body.GetWorldEngine()
	childEngineID := body.GetWorldEngineID()
	childWS := world.NewEngineWorldState(childEngine, true)
	clusterKey := strings.TrimSpace(req.ClusterKey)
	if clusterKey == "" {
		clusterKey = defaultClusterKey
	}
	sender := req.Sender
	if sender == "" && body.GetSharedObject() != nil {
		sender = body.GetSharedObject().GetPeerID()
	}

	// Wrap the child WorldEngine in its fail-closed ChildSpacePolicy boundary.
	policy := buildRunChildPolicy(childSpaceID, req.ParentSpaceID, req.ReadInputs, req.PromoteTargets)
	child, err := os_build.NewChildSpace(policy, childEngine, childWS, sender)
	if err != nil {
		mountRef.Release()
		runCancel()
		return nil, err
	}

	// Start the real Forge Cluster, Worker, and Bubblewrap ExecController inside child.
	workerPeerID, stopWorker, workerLostCh, err := StartLocalSandboxWorker(
		runCtx,
		p.le,
		p.b,
		childEngine,
		childEngineID,
		childWS,
		clusterKey,
		req.Device,
		sender,
		p.runtime,
		p.consent,
	)
	if err != nil {
		mountRef.Release()
		runCancel()
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "bootstrap child space forge worker: %v", err)
	}

	// Compose an idempotent teardown closure releasing worker controllers, mount, and context.
	var once sync.Once
	release := func() {
		once.Do(func() {
			stopWorker()
			mountRef.Release()
			runCancel()
		})
	}
	return &IsolatedRunSpace{
		Child:        child,
		ChildSpaceID: childSpaceID,
		EngineID:     childEngineID,
		ClusterKey:   clusterKey,
		WorkerPeerID: workerPeerID,
		WorkerLostCh: workerLostCh,
		Release:      release,
	}, nil
}

// OpenRunSpace mounts an existing disposable run sub-Space by its SharedObject
// ID for crash-safe WatchBuildRun reconnect or InspectArtifactTree readback.
func (p *SpacewaveSubSpaceProvisioner) OpenRunSpace(
	ctx context.Context,
	childSpaceID string,
) (*os_build.ChildSpace, func(), error) {
	// Reconstruct the child Space SharedObjectRef from parentEngineID and childSpaceID.
	if p == nil || p.b == nil {
		return nil, nil, errors.Wrap(ErrSubSpaceUnavailable, "controller bus is required")
	}
	cleanID := strings.TrimSpace(childSpaceID)
	if cleanID == "" {
		return nil, nil, errors.Wrap(ErrRunNotFound, "child_space_id is required")
	}
	parentRef, ok := space.SharedObjectRefFromEngineId(p.parentEngineID)
	if !ok {
		return nil, nil, errors.Wrapf(ErrSubSpaceUnavailable, "invalid parent space engine id %q", p.parentEngineID)
	}
	if cleanID == parentRef.GetBlockStoreId() || cleanID == parentRef.GetProviderResourceRef().GetId() {
		return nil, nil, errors.Wrapf(ErrAccessDenied, "child_space_id %q cannot target parent space", cleanID)
	}

	// Build the SharedObjectRef for cleanID within the parent's provider account.
	provID := parentRef.GetProviderResourceRef().GetProviderId()
	accID := parentRef.GetProviderResourceRef().GetProviderAccountId()
	childRef := sobject.NewSharedObjectRef(provID, accID, cleanID, cleanID)

	// Mount the existing disposable child Space and verify its WorldEngine.
	mounted, mountRef, err := space.ExMountSpaceSoBody(ctx, p.b, childRef, false, nil)
	if err != nil {
		return nil, nil, errors.Wrapf(ErrRunNotFound, "mount child space %s: %v", cleanID, err)
	}
	body := mounted.GetSharedObjectBody()
	if body == nil || body.GetWorldEngine() == nil {
		mountRef.Release()
		return nil, nil, errors.Wrapf(ErrRunNotFound, "child space %s has no world engine", cleanID)
	}

	// Wrap the mounted WorldEngine in a read-only ChildSpace handle for reconnect.
	policy := &os_build.ChildSpacePolicy{
		ChildSpaceID:    cleanID,
		ParentSpaceID:   parentRef.GetProviderResourceRef().GetId(),
		AllowedBackends: map[string]struct{}{forge_sandbox.BackendBwrap: {}},
	}
	childWS := world.NewEngineWorldState(body.GetWorldEngine(), true)
	child, err := os_build.NewChildSpace(policy, body.GetWorldEngine(), childWS, "")
	if err != nil {
		mountRef.Release()
		return nil, nil, err
	}
	var once sync.Once
	return child, func() { once.Do(mountRef.Release) }, nil
}

// StartLocalSandboxWorker attaches Forge World ops, a Cluster, a Worker, and a
// Bubblewrap-isolated forge/lib/sandbox controller stack to childEngine on b.
// It fails closed when runtime is nil (never falls back to host execution).
func StartLocalSandboxWorker(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	childEngine world.Engine,
	childEngineID string,
	childWS world.WorldState,
	clusterKey string,
	device *os_space.ApprovedDevice,
	sender peer.ID,
	runtime forge_sandbox.SandboxRuntime,
	consent forge_sandbox.PolicyConsent,
) (string, func(), <-chan struct{}, error) {
	// Refuse to boot an unsandboxed Worker without a real SandboxRuntime.
	if b == nil || childEngine == nil || childWS == nil {
		return "", nil, nil, errors.Wrap(ErrSubSpaceUnavailable, "bus, child engine, and world state are required")
	}
	if runtime == nil {
		return "", nil, nil, errors.Wrap(ErrAccessDenied, "bwrap sandbox runtime is required")
	}
	if device == nil || strings.TrimSpace(device.WorkerKey) == "" {
		return "", nil, nil, errors.Wrap(ErrDeviceNotApproved, "approved device with forge worker is required")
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

	// Create a dedicated per-run ControllerBus so this run's Forge factories,
	// WorkerAdmission, and LookupWorldEngine never collide on the shared host bus.
	runBusCtx, cancelRunBus := context.WithCancel(ctx)
	runBus, sr, err := cbc.NewCoreBus(runBusCtx, le)
	if err != nil {
		cancelRunBus()
		return "", nil, nil, errors.Wrap(err, "create isolated child run bus")
	}
	cleanups = append(cleanups, cancelRunBus)

	// Lend ONLY this disposable child WorldEngine under childEngineID on runBus.
	engRel, err := runBus.AddController(runBusCtx, world.NewEngineController(childEngineID, childEngine), nil)
	if err != nil {
		rollback()
		return "", nil, nil, errors.Wrap(err, "lend child world engine to run bus")
	}
	cleanups = append(cleanups, engRel)

	// Attach Forge World operation handlers for the disposable child engine ID.
	opCtrl := world.NewLookupOpController(
		"forge-ops-os-build-"+childEngineID,
		childEngineID,
		world.NewSchema(forge_world.Types).LookupOp,
	)
	opRel, err := runBus.AddController(runBusCtx, opCtrl, nil)
	if err != nil {
		rollback()
		return "", nil, nil, errors.Wrap(err, "add child space forge ops controller")
	}
	cleanups = append(cleanups, opRel)

	// Create the ephemeral Worker peer, Forge Cluster, and Forge Worker objects first
	// so the official WorkerAdmission binds to the exact live Worker peer ID.
	workerPeer, peerRel, err := seedChildClusterAndWorker(runBusCtx, le, runBus, childWS, clusterKey, device.WorkerKey, sender)
	if err != nil {
		rollback()
		return "", nil, nil, err
	}
	cleanups = append(cleanups, peerRel)

	// Initialize the sandbox registry and reuse official WorkerAdmission so concurrent
	// tasks wait cleanly on capacity object root changes without polling.
	reg, err := forge_sandbox.NewRegistry(runBusCtx, runtime)
	if err != nil {
		rollback()
		return "", nil, nil, errors.Wrap(err, "create sandbox registry")
	}
	workerAdm, stopRenew, err := startChildWorkerAdmission(runBusCtx, le, childEngine, childEngineID, workerPeer.GetPeerID(), reg, device)
	if err != nil {
		rollback()
		return "", nil, nil, err
	}
	cleanups = append(cleanups, func() {
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), childWorkerCloseTimeout)
		defer cancelStop()
		if closeErr := workerAdm.Close(stopCtx); closeErr != nil {
			le.WithError(closeErr).Warn("drain child worker capacity on exit")
		}
	})
	cleanups = append(cleanups, stopRenew)

	// Register Forge and sandbox controller factories strictly on runBus.
	sr.AddFactory(cluster_controller.NewFactory(runBus))
	sr.AddFactory(task_controller.NewFactory(runBus))
	sr.AddFactory(pass_controller.NewFactory(runBus))
	sr.AddFactory(exec_controller.NewFactory(runBus))
	sr.AddFactory(forge_lib_sandbox.NewWorkerFactory(runBus, workerAdm.SandboxAdmission(), reg, consent))

	// Prepare the worker-loss signal channel and shutdown guard.
	workerLostCh := make(chan struct{})
	var closeLostOnce sync.Once
	var shuttingDown sync.Mutex
	isStopping := false

	// Start the live Forge WorkerController on runBus and signal workerLostCh on unexpected exit.
	workerCfg := worker_controller.NewConfig(childEngineID, device.WorkerKey, workerPeer.GetPeerID(), true)
	workerCtrl := worker_controller.NewController(le, runBus, workerCfg)
	workerRel, err := runBus.AddController(runBusCtx, workerCtrl, func(_ error) {
		// Signal workerLostCh if WorkerController exits unexpectedly before stop().
		shuttingDown.Lock()
		stopping := isStopping
		shuttingDown.Unlock()
		if !stopping {
			closeLostOnce.Do(func() { close(workerLostCh) })
		}
	})
	if err != nil {
		rollback()
		return "", nil, nil, errors.Wrap(err, "start child forge worker controller")
	}
	cleanups = append(cleanups, workerRel)

	// Return an idempotent stop function that marks intentional shutdown before releasing.
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			shuttingDown.Lock()
			isStopping = true
			shuttingDown.Unlock()
			rollback()
		})
	}
	return workerPeer.GetPeerID().String(), stop, workerLostCh, nil
}

// startChildWorkerAdmission constructs the official sdk/forge/world WorkerAdmission,
// applies the approved Device's bounded capacity declaration, and keeps the owner
// claim renewing until the returned stop callback runs.
func startChildWorkerAdmission(
	ctx context.Context,
	le *logrus.Entry,
	childEngine world.Engine,
	childEngineID string,
	workerPeerID peer.ID,
	reg *forge_sandbox.Registry,
	device *os_space.ApprovedDevice,
) (*s4wave_forge_world.WorkerAdmission, func(), error) {
	// Construct the official WorkerAdmission bound to this child Worker peer and bwrap stopper.
	milliCPU, memBytes := effectiveWorkerCapacity(device)
	workerAdm := s4wave_forge_world.NewWorkerAdmission(
		childEngine,
		device.WorkerKey,
		workerPeerID,
		"os-build-"+childEngineID,
		forge_lib_sandbox.NewStopper(reg, nil),
	)
	decl := &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: device.WorkerKey,
		MilliCpu:        milliCPU,
		MemoryBytes:     memBytes,
		Backends:        []string{forge_sandbox.BackendBwrap},
	}

	// Apply the bounded declaration before starting lease renewal.
	if err := workerAdm.ApplyDeclaration(ctx, device.DeviceKey, decl); err != nil {
		return nil, nil, errors.Wrap(err, "apply child worker admission declaration")
	}

	// Renew the Worker claim and active reservation leases across long-running builds.
	renewCtx, cancelRenew := context.WithCancel(context.WithoutCancel(ctx))
	renewDone := make(chan struct{})
	go func() {
		// Periodically renew the Worker claim and active leases until stopRenew runs.
		defer close(renewDone)
		//gostyle:timer deadline
		ticker := time.NewTicker(forge_runtime.DefaultOwnerLeaseDuration / 3)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				callCtx, cancelCall := context.WithTimeout(renewCtx, forge_runtime.DefaultOwnerLeaseDuration/4)
				err := workerAdm.Renew(callCtx)
				cancelCall()
				if err != nil && renewCtx.Err() == nil {
					le.WithError(err).Warn("renew child worker admission lease")
				}
			}
		}
	}()
	stopRenew := func() {
		cancelRenew()
		<-renewDone
	}
	return workerAdm, stopRenew, nil
}

// seedChildClusterAndWorker creates an ephemeral Worker peer controller and
// seeds the Forge Cluster and Worker objects inside childWS.
func seedChildClusterAndWorker(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	childWS world.WorldState,
	clusterKey string,
	workerKey string,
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
	if _, _, err := forge_cluster.CreateCluster(ctx, childWS, clusterKey, "os-build", workerPeer.GetPeerID(), sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "create child forge cluster")
	}
	if _, _, err := forge_worker.CreateWorker(ctx, childWS, workerKey, "os-build-worker", []*identity.Keypair{kp}, sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "create child forge worker")
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, childWS, clusterKey, workerKey, sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "assign child worker to cluster")
	}
	return workerPeer, peerRel, nil
}

// buildRunChildPolicy builds the fail-closed ChildSpacePolicy for one build run.
func buildRunChildPolicy(
	childSpaceID string,
	parentSpaceID string,
	readInputs map[string]struct{},
	promoteTargets map[string]struct{},
) *os_build.ChildSpacePolicy {
	// Copy caller-supplied maps defensively so later mutations cannot alter policy.
	reads := make(map[string]struct{}, len(readInputs))
	for k := range readInputs {
		reads[k] = struct{}{}
	}
	promotes := make(map[string]struct{}, len(promoteTargets))
	for k := range promoteTargets {
		promotes[k] = struct{}{}
	}
	return &os_build.ChildSpacePolicy{
		ChildSpaceID:        childSpaceID,
		ParentSpaceID:       parentSpaceID,
		ReadInputs:          reads,
		WriteOutputPrefixes: []string{"forge/job/os-", "os/build/run/"},
		AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
		PromoteTargets:      promotes,
	}
}

// formatRunSpaceName converts runID into a Spacewave-valid Space name (1-64
// characters, starting with a letter, no trailing punctuation).
func formatRunSpaceName(runID string) string {
	// Keep only ASCII letters, digits, and single dashes under the "os-build-" prefix.
	var b strings.Builder
	b.WriteString("os-build-")
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(runID)) {
		if b.Len() >= 60 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	name := strings.TrimRight(b.String(), "-")
	if name == "" || name == "os-build" {
		return "os-build-run"
	}
	return name
}

// effectiveWorkerCapacity returns the bounded CPU and memory capacity for
// device, substituting defaultWorkerMilliCPU and defaultWorkerMemoryBytes when
// either field is zero.
func effectiveWorkerCapacity(device *os_space.ApprovedDevice) (uint64, uint64) {
	// Fall back to production worker defaults whenever device leaves a bound zero.
	milliCPU := uint64(defaultWorkerMilliCPU)
	memBytes := uint64(defaultWorkerMemoryBytes)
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

// _ enforces interface compliance at compile time.
var _ SubSpaceProvisioner = (*SpacewaveSubSpaceProvisioner)(nil)
