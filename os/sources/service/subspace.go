package os_sources_service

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
	os_space "github.com/s4wave/spacewave/os/space"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_forge_world "github.com/s4wave/spacewave/sdk/forge/world"
	"github.com/sirupsen/logrus"
)

const (
	// defaultClusterKey names the Forge Cluster created inside each disposable staging sub-Space.
	defaultClusterKey = "forge/cluster/os-sources"
	// defaultWorkerMilliCPU is the fallback Worker CPU envelope when Device leaves it zero.
	defaultWorkerMilliCPU = 2000
	// defaultWorkerMemoryBytes is the fallback Worker memory envelope (4 GiB).
	defaultWorkerMemoryBytes = 4 << 30
	// childWorkerCloseTimeout bounds WorkerAdmission.Close drain during sub-Space
	// teardown so an already-closed RefCountEngine never stalls process exit.
	childWorkerCloseTimeout = 2 * time.Second
)

// SpacewaveSubSpaceProvisioner creates and mounts real Spacewave disposable
// sub-Spaces via ProviderAccount.CreateSharedObject and space.ExMountSpaceSoBody,
// attaching a real Bubblewrap Forge Cluster and Worker inside each child Space.
type SpacewaveSubSpaceProvisioner struct {
	// le records child sub-Space lifecycle events.
	le *logrus.Entry
	// b is the ControllerBus hosting providers and Space mounts.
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

// CreateSourceSpace creates a fresh disposable Space via the parent Space's
// ProviderAccount, mounts it via space.ExMountSpaceSoBody, and boots a real
// Bubblewrap Forge Cluster and Worker inside it on a dedicated per-handoff bus.
func (p *SpacewaveSubSpaceProvisioner) CreateSourceSpace(
	ctx context.Context,
	req CreateSourceSpaceRequest,
) (*IsolatedSourceSpace, error) {
	// Extract the parent Space provider and account identifiers from parentEngineID.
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

	// Create a new isolated disposable Space SharedObject with a fresh ULID.
	childSpaceID := ulid.NewULID()
	meta, err := space.NewSharedObjectMeta(formatSourceSpaceName(req.HandoffID))
	if err != nil {
		return nil, errors.Wrap(ErrSubSpaceUnavailable, err.Error())
	}
	childRef, err := soFeature.CreateSharedObject(ctx, childSpaceID, meta, sobject.OwnerTypeAccount, accID)
	if err != nil {
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "create source staging sub-space: %v", err)
	}

	// Mount the disposable child Space on a service-owned lifecycle context.
	baseLifecycle := req.LifecycleCtx
	if baseLifecycle == nil {
		baseLifecycle = context.WithoutCancel(ctx)
	}
	runCtx, runCancel := context.WithCancel(baseLifecycle)
	mounted, mountRef, err := space.ExMountSpaceSoBody(runCtx, p.b, childRef, false, nil)
	if err != nil {
		runCancel()
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "mount source staging sub-space %s: %v", childSpaceID, err)
	}
	body := mounted.GetSharedObjectBody()
	if body == nil || body.GetWorldEngine() == nil {
		mountRef.Release()
		runCancel()
		return nil, errors.Wrapf(ErrSubSpaceUnavailable, "mounted sub-space %s has no world engine", childSpaceID)
	}

	// Build child WorldState, cluster key, and writer peer identity.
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

	// Boot the Bubblewrap Forge Cluster and Worker inside the child Space.
	workerPeerID, stopWorker, err := StartLocalSandboxWorker(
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

	// Return an idempotent cleanup closure releasing worker controllers, mount, and context.
	var once sync.Once
	release := func() {
		once.Do(func() {
			stopWorker()
			mountRef.Release()
			runCancel()
		})
	}
	return &IsolatedSourceSpace{
		ChildSpaceID: childSpaceID,
		EngineID:     childEngineID,
		Engine:       childEngine,
		WorldState:   childWS,
		ClusterKey:   clusterKey,
		WorkerPeerID: workerPeerID,
		Sender:       sender,
		Release:      release,
	}, nil
}

// OpenSourceSpace mounts an existing disposable child Space by SharedObject ID
// for crash-safe WatchHandoff, InspectHandoff, or PromoteHandoff readback.
func (p *SpacewaveSubSpaceProvisioner) OpenSourceSpace(
	ctx context.Context,
	childSpaceID string,
) (world.WorldState, func(), error) {
	// Reconstruct the child SharedObjectRef and reject any parent Space ID target.
	if p == nil || p.b == nil {
		return nil, nil, errors.Wrap(ErrSubSpaceUnavailable, "controller bus is required")
	}
	cleanID := strings.TrimSpace(childSpaceID)
	if cleanID == "" {
		return nil, nil, errors.Wrap(ErrHandoffNotFound, "child_space_id is required")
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

	// Mount the child Space and return a read-only WorldState handle with idempotent release.
	mounted, mountRef, err := space.ExMountSpaceSoBody(ctx, p.b, childRef, false, nil)
	if err != nil {
		return nil, nil, errors.Wrapf(ErrHandoffNotFound, "mount child space %s: %v", cleanID, err)
	}
	body := mounted.GetSharedObjectBody()
	if body == nil || body.GetWorldEngine() == nil {
		mountRef.Release()
		return nil, nil, errors.Wrapf(ErrHandoffNotFound, "child space %s has no world engine", cleanID)
	}
	var once sync.Once
	return world.NewEngineWorldState(body.GetWorldEngine(), true), func() { once.Do(mountRef.Release) }, nil
}

// StartLocalSandboxWorker attaches Forge World ops, a Cluster, a Worker, and a
// Bubblewrap-isolated forge/lib/sandbox controller stack to childEngine on a
// dedicated per-handoff ControllerBus so concurrent or sequential handoffs
// never collide on the shared host bus. It fails closed when runtime is nil.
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
) (string, func(), error) {
	// Require bus, child engine, approved device, and a real bwrap SandboxRuntime.
	if b == nil || childEngine == nil || childWS == nil {
		return "", nil, errors.Wrap(ErrSubSpaceUnavailable, "bus, child engine, and world state are required")
	}
	if runtime == nil {
		return "", nil, errors.Wrap(ErrAccessDenied, "bwrap sandbox runtime is required")
	}
	if device == nil || strings.TrimSpace(device.WorkerKey) == "" {
		return "", nil, errors.Wrap(ErrDeviceNotApproved, "approved device with forge worker is required")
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

	// Create a dedicated per-handoff ControllerBus so this handoff's Forge factories,
	// WorkerAdmission, and LookupWorldEngine never collide on the shared host bus.
	runBusCtx, cancelRunBus := context.WithCancel(ctx)
	runBus, sr, err := cbc.NewCoreBus(runBusCtx, le)
	if err != nil {
		cancelRunBus()
		return "", nil, errors.Wrap(err, "create isolated child run bus")
	}
	cleanups = append(cleanups, cancelRunBus)

	// Lend ONLY this disposable child WorldEngine under childEngineID on runBus.
	engRel, err := runBus.AddController(runBusCtx, world.NewEngineController(childEngineID, childEngine), nil)
	if err != nil {
		rollback()
		return "", nil, errors.Wrap(err, "lend child world engine to run bus")
	}
	cleanups = append(cleanups, engRel)

	// Attach Forge World operation handlers for the disposable child engine ID on runBus.
	opCtrl := world.NewLookupOpController(
		"forge-ops-os-sources-"+childEngineID,
		childEngineID,
		world.NewSchema(forge_world.Types).LookupOp,
	)
	opRel, err := runBus.AddController(runBusCtx, opCtrl, nil)
	if err != nil {
		rollback()
		return "", nil, errors.Wrap(err, "add child space forge ops controller")
	}
	cleanups = append(cleanups, opRel)

	// Create the ephemeral Worker peer, Forge Cluster, and Forge Worker objects first
	// so the official WorkerAdmission binds to the exact live Worker peer ID.
	workerPeer, peerRel, err := seedChildClusterAndWorker(runBusCtx, le, runBus, childWS, clusterKey, device.WorkerKey, sender)
	if err != nil {
		rollback()
		return "", nil, err
	}
	cleanups = append(cleanups, peerRel)

	// Initialize the sandbox registry and official WorkerAdmission on childEngine.
	reg, err := forge_sandbox.NewRegistry(runBusCtx, runtime)
	if err != nil {
		rollback()
		return "", nil, errors.Wrap(err, "create sandbox registry")
	}
	workerAdm, stopRenew, err := startChildWorkerAdmission(runBusCtx, le, childEngine, childEngineID, workerPeer.GetPeerID(), reg, device)
	if err != nil {
		rollback()
		return "", nil, err
	}
	cleanups = append(cleanups, func() {
		// Drain active worker capacity with a bounded timeout on shutdown.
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

	// Start the live Forge WorkerController on runBus and return an idempotent stop closure.
	workerCfg := worker_controller.NewConfig(childEngineID, device.WorkerKey, workerPeer.GetPeerID(), true)
	workerCtrl := worker_controller.NewController(le, runBus, workerCfg)
	workerRel, err := runBus.AddController(runBusCtx, workerCtrl, nil)
	if err != nil {
		rollback()
		return "", nil, errors.Wrap(err, "start child forge worker controller")
	}
	cleanups = append(cleanups, workerRel)
	var stopOnce sync.Once
	return workerPeer.GetPeerID().String(), func() { stopOnce.Do(rollback) }, nil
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
	milliCPU := device.MilliCPU
	if milliCPU == 0 {
		milliCPU = defaultWorkerMilliCPU
	}
	memBytes := device.MemoryBytes
	if memBytes == 0 {
		memBytes = defaultWorkerMemoryBytes
	}
	workerAdm := s4wave_forge_world.NewWorkerAdmission(
		childEngine,
		device.WorkerKey,
		workerPeerID,
		"os-sources-"+childEngineID,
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

	// Renew the Worker claim and active reservation leases across long-running staging jobs.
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
// seeds the Forge Cluster and Worker World objects inside childWS.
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

	// Create the Cluster and Worker objects and bind the Worker to the Cluster.
	if sender == "" {
		sender = workerPeer.GetPeerID()
	}
	if _, _, err := forge_cluster.CreateCluster(ctx, childWS, clusterKey, "os-sources", workerPeer.GetPeerID(), sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "create child forge cluster")
	}
	if _, _, err := forge_worker.CreateWorker(ctx, childWS, workerKey, "os-sources-worker", []*identity.Keypair{kp}, sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "create child forge worker")
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, childWS, clusterKey, workerKey, sender); err != nil {
		peerRel()
		return nil, nil, errors.Wrap(err, "assign child worker to cluster")
	}
	return workerPeer, peerRel, nil
}

// formatSourceSpaceName converts handoffID into a Spacewave-valid Space name.
func formatSourceSpaceName(handoffID string) string {
	// Keep ASCII letters, digits, and single dashes under the "os-sources-" prefix.
	var b strings.Builder
	b.WriteString("os-sources-")
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(handoffID)) {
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
	if name == "" || name == "os-sources" {
		return "os-sources-stage"
	}
	return name
}

// _ is a type assertion.
var _ SubSpaceProvisioner = (*SpacewaveSubSpaceProvisioner)(nil)
