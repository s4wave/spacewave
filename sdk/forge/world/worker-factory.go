//go:build !tinygo

package s4wave_forge_world

import (
	"context"
	"crypto/rand"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	resolver_ctrl "github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	core_space "github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/world"
	cluster_controller "github.com/s4wave/spacewave/forge/cluster/controller"
	exec_controller "github.com/s4wave/spacewave/forge/execution/controller"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	forge_lib_docker "github.com/s4wave/spacewave/forge/lib/docker"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_lib_skiffos "github.com/s4wave/spacewave/forge/lib/skiffos"
	forge_lib_skiffos_audit "github.com/s4wave/spacewave/forge/lib/skiffos/audit"
	forge_lib_skiffos_update "github.com/s4wave/spacewave/forge/lib/skiffos/update"
	forge_lib_util_presence "github.com/s4wave/spacewave/forge/lib/util/presence"
	pass_controller "github.com/s4wave/spacewave/forge/pass/controller"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	task_controller "github.com/s4wave/spacewave/forge/task/controller"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_process "github.com/s4wave/spacewave/sdk/process"
	sandbox_reconciler "github.com/s4wave/spacewave/sdk/sandbox/reconciler"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// forgeWorkerFactory creates a ForgeWorker resource with
// PersistentExecutionService. The factory checks that the local session peer
// is linked to the Worker and returns a nil invoker for an unlinked session.
// Each linked session runs its own worker loop.
func forgeWorkerFactory(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	engine world.Engine,
	ws world.WorldState,
	objectKey string,
) (srpc.Invoker, func(), error) {
	// Require a World state before constructing the Worker resource.
	if ws == nil {
		return nil, nil, objecttype.ErrWorldStateRequired
	}

	// Get the local session peer ID from context.
	sessionPeerID := objecttype.SessionPeerIDFromContext(ctx)
	if len(sessionPeerID) == 0 {
		// No session peer ID is available. The session cannot run as a worker.
		return nil, func() {}, nil
	}

	// A Worker may serve several Device peers. This session runs only when linked.
	linked, err := workerKeypairFor(ctx, ws, objectKey, sessionPeerID)
	if err != nil {
		return nil, nil, err
	}
	if linked == nil {
		return nil, func() {}, nil
	}
	workerPeer, err := workerPeerFromKeypair(linked, sessionPeerID)
	if err != nil {
		return nil, nil, err
	}

	// Read the operator's host access from this process, then build the host
	// sandbox registry with declaration-backed local consent and
	// combine its stopper with Docker's stopper.
	engineID := objecttype.EngineIDFromContext(ctx)
	host := forge_hostaccess.FromEnv()
	consent := &workerConsentGate{host: host}
	sandboxRegistry, err := newHostSandboxRegistry(ctx, engine, consent, host)
	if err != nil {
		return nil, nil, errors.Wrap(err, "build sandbox runtime registry")
	}
	stopper := forge_lib_sandbox.NewStopper(
		sandboxRegistry,
		forge_lib_docker.NewStopper(forge_lib_docker.NewExecDockerRunner(), host),
	)

	// Construct the linked Worker admission and execution service, binding
	// local consent immediately.
	admission := NewWorkerAdmission(engine, objectKey, sessionPeerID, rand.Text(), stopper)
	consent.bind(admission)
	resource := &forgeWorkerResource{
		objectKey:       objectKey,
		engine:          engine,
		ws:              ws,
		b:               b,
		le:              le,
		peerID:          sessionPeerID,
		workerPeer:      workerPeer,
		engineID:        engineID,
		admission:       admission,
		sandboxRegistry: sandboxRegistry,
		sandboxConsent:  consent,
		host:            host,
		openDeclarationWatch: func(ctx context.Context, b bus.Bus) (workerDeclarationStream, error) {
			return openWorkerDeclarationWatch(ctx, b, engineID)
		},
	}
	mux := resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return s4wave_process.SRPCRegisterPersistentExecutionService(mux, resource)
	})
	return mux, func() {}, nil
}

// workerKeypairFor returns the Worker keypair linked to the session peer, or
// nil when the session peer is not linked to this Worker.
func workerKeypairFor(ctx context.Context, ws world.WorldState, objectKey string, sessionPeerID peer.ID) (*identity.Keypair, error) {
	kps, _, err := forge_worker.CollectWorkerKeypairs(ctx, ws, objectKey)
	if err != nil {
		return nil, err
	}
	for _, kp := range kps {
		pid, err := kp.ParsePeerID()
		if err != nil {
			return nil, err
		}
		if pid == sessionPeerID {
			return kp, nil
		}
	}
	return nil, nil
}

// workerPeerFromKeypair builds the local Worker peer from its linked keypair.
// A hash-based peer ID does not embed its public key, so the keypair's signed
// bundle supplies it; a legacy IDENTITY ID still resolves from the ID alone.
func workerPeerFromKeypair(kp *identity.Keypair, peerID peer.ID) (peer.Peer, error) {
	// A legacy keypair carries no bundle; its ID embeds the public key.
	bundle := kp.GetKeyBundle()
	if bundle.SizeVT() == 0 {
		workerPeer, err := peer.NewPeerWithID(peerID)
		if err != nil {
			return nil, errors.Wrap(err, "build worker peer")
		}
		return workerPeer, nil
	}

	// Verify the bundle and require it to name the linked session peer.
	workerPeer, err := peer.NewPeerWithBundle(bundle)
	if err != nil {
		return nil, errors.Wrap(err, "build worker peer from key bundle")
	}
	if workerPeer.GetPeerID() != peerID {
		return nil, errors.Errorf("worker key bundle names peer %s, want %s", workerPeer.GetPeerID(), peerID)
	}
	return workerPeer, nil
}

// workerConsentGate forwards sandbox PolicyConsent checks to the owning
// WorkerAdmission once constructed, failing closed while unbound, and refuses
// host access the operator has not granted.
type workerConsentGate struct {
	// host is the host access this Worker grants.
	host *forge_hostaccess.Policy
	// admission is bound immediately after WorkerAdmission construction.
	admission atomic.Pointer[WorkerAdmission]
}

// bind connects the gate to admission.
func (g *workerConsentGate) bind(admission *WorkerAdmission) {
	g.admission.Store(admission)
}

// CheckConsent checks the bound WorkerAdmission, failing closed if unbound,
// then the spec's host access.
func (g *workerConsentGate) CheckConsent(
	ctx context.Context,
	spaceID string,
	backendID string,
	spec *forge_sandbox.SandboxSpec,
) error {
	// Require the active declaration to approve the backend.
	adm := g.admission.Load()
	if adm == nil {
		return errors.Wrapf(forge_sandbox.ErrPolicyDenied, "worker admission unbound for backend %q", backendID)
	}
	if err := adm.CheckConsent(ctx, spaceID, backendID, spec); err != nil {
		return err
	}

	// Refuse host programs and paths the operator has not granted.
	return forge_sandbox.CheckHostAccess(spec, backendID, g.host)
}

// forgeWorkerResource implements PersistentExecutionService for a Forge Worker.
type forgeWorkerResource struct {
	// objectKey identifies the persistent worker object.
	objectKey string
	// engine commits World ops for sandbox observations and display objects.
	engine world.Engine
	// ws is the borrowed worker world state.
	ws world.WorldState
	// b owns the execution's controllers.
	b bus.Bus
	// le reports worker failures.
	le *logrus.Entry
	// peerID supplies the local worker authority.
	peerID peer.ID
	// workerPeer is the local Worker peer built from its linked keypair.
	workerPeer peer.Peer
	// engineID identifies the worker's World engine.
	engineID string
	// admission owns this Worker's sole capacity claim and Docker lifecycle.
	admission workerRuntime
	// sandboxRegistry holds the host's SandboxRuntime adapters.
	sandboxRegistry *forge_sandbox.Registry
	// sandboxConsent enforces daemon-owned Worker declaration consent.
	sandboxConsent forge_sandbox.PolicyConsent
	// host is the host access this Worker grants.
	host *forge_hostaccess.Policy
	// openDeclarationWatch connects the Worker to the daemon-owned declaration.
	openDeclarationWatch func(context.Context, bus.Bus) (workerDeclarationStream, error)
	// renewTick supplies a controlled renewal clock in tests.
	renewTick <-chan time.Time
}

// workerRuntime is the Worker's capacity and Docker admission contract.
type workerRuntime interface {
	forge_lib_docker.Admission
	// ApplyDeclaration claims the declared capacity, or drains it when the declaration is nil.
	ApplyDeclaration(context.Context, string, *s4wave_device.ForgeWorkerDeclaration) error
	// Renew extends the Worker's owner claim.
	Renew(context.Context) error
	// Close drains the Worker's remaining runtimes on a clean exit.
	Close(context.Context) error
}

// workerDeclaration is one revision of what the Device tells its Worker.
type workerDeclaration struct {
	// declaration is the declared Worker, or nil while the Device declares none.
	declaration *s4wave_device.ForgeWorkerDeclaration
	// deviceKey is the object key of the enrolled Device.
	deviceKey string
	// imageSigners are the peers whose signed releases the Device's policy accepts
	// as sandbox roots.
	imageSigners []peer.ID
}

// workerDeclarationStream receives current and changed Forge Worker declarations.
type workerDeclarationStream interface {
	// Recv returns the first or next value.
	Recv() (*workerDeclaration, error)
	// Close ends the watch.
	Close()
}

// Execute implements SRPCPersistentExecutionServiceServer.
// Sends RUNNING status, registers forge controller factories on the bus,
// starts the forge WorkerController which discovers assigned objects and
// starts Cluster/Task/Pass/Execution controllers, then serves until the stream
// is canceled or the WorkerController exits.
func (r *forgeWorkerResource) Execute(
	req *s4wave_process.ExecuteRequest,
	stream s4wave_process.SRPCPersistentExecutionService_ExecuteStream,
) error {
	// Open the daemon declaration watch for this Worker execution.
	ctx := stream.Context()
	le := r.le.WithField("worker", r.objectKey)
	watch, err := r.openDeclarationWatch(ctx, r.b)
	if err != nil {
		return errors.Wrap(err, "watch forge worker declaration")
	}
	var watchDone <-chan struct{}
	defer func() {
		watch.Close()
		if watchDone != nil {
			<-watchDone
		}
	}()

	// Read the initial declaration and enrolled Device before starting Worker work.
	declared, err := watch.Recv()
	if err != nil {
		return errors.Wrap(err, "initial forge worker declaration")
	}

	// Keep the owner claim renewing through the bounded Docker stop and
	// durable credit. Stream cancellation only stops new Worker work.
	renewCtx, cancelRenew := context.WithCancel(context.WithoutCancel(ctx))
	renewDone := make(chan struct{})
	renewErr := make(chan error, 1)
	go func() {
		defer close(renewDone)
		renewTick := r.renewTick
		if renewTick == nil {
			//gostyle:timer deadline
			renew := time.NewTicker(forge_runtime.DefaultOwnerLeaseDuration / 3)
			defer renew.Stop()
			renewTick = renew.C
		}
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-renewTick:
				if err := r.admission.Renew(renewCtx); err != nil {
					select {
					case renewErr <- err:
					default:
					}
				}
			}
		}
	}()
	defer func() {
		cancelRenew()
		<-renewDone
	}()

	// Stop the sandboxes an earlier daemon left running before this Worker counts
	// or starts any. They hold the disks and memory the ledger is about to credit.
	// The ledger keeps the capacity of one that would not stop.
	reaped, err := r.sandboxRegistry.ReapOrphans(ctx)
	if err != nil {
		le.WithError(err).Error("stop orphaned sandboxes")
	}
	if len(reaped) != 0 {
		le.WithField("sandboxes", reaped).Warn("stopped sandboxes whose daemon had died")
	}
	defer func() {
		// Every owner has stopped its sandboxes by now, so this stops only what an
		// owner could not.
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), forge_runtime.DefaultOwnerLeaseDuration/3)
		if err := r.sandboxRegistry.StopAll(stopCtx); err != nil {
			le.WithError(err).Warn("stop remaining sandboxes on exit")
		}
		cancelStop()
	}()

	// Apply the initial declaration and retain cleanup custody on exit.
	if err := r.admission.ApplyDeclaration(ctx, declared.deviceKey, declared.declaration); err != nil {
		if !logHeldStop(le, err) {
			return errors.Wrap(err, "observe worker capacity")
		}
	}
	defer func() {
		// A stop that exceeds this deadline retains its World pending-stop
		// reservation and debit for the next owner to reconcile.
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), forge_runtime.DefaultOwnerLeaseDuration/3)
		if err := r.admission.Close(stopCtx); err != nil {
			le.WithError(err).Warn("drain Worker capacity on exit")
		}
		cancelStop()
	}()

	// Publish the initial running status for the Worker execution.
	if err := stream.Send(&s4wave_process.ExecuteStatus{
		State: s4wave_process.ExecutionState_ExecutionState_RUNNING,
	}); err != nil {
		return err
	}

	// Attach the local Worker peer controller for this execution.
	peerCtrl := peer_controller.NewController(le, r.workerPeer)
	peerRelease, err := r.b.AddController(ctx, peerCtrl, nil)
	if err != nil {
		return errors.Wrap(err, "add worker peer controller")
	}
	defer peerRelease()

	// Build the Space-aware exec handler bridge factories, so the execution
	// controller dispatches to SpaceExecRegistry handlers. The plugin bridge
	// receives the bus so it can load plugin-owned exec services.
	execRegistry := space_exec.NewDefaultRegistryWithBus(r.b)
	bridgeFactories := space_exec.BridgeFactories(execRegistry)

	// Construct the reconciler of kept sandboxes. Forge sandbox tasks share its
	// mount resolver, so both use the same caches and approved image signers.
	reconciler := sandbox_reconciler.New(le, r.b, r.engine, r.ws, r.peerID, r.objectKey, declared.deviceKey, r.sandboxRegistry, r.sandboxConsent)
	if ref, ok := core_space.SharedObjectRefFromEngineId(r.engineID); ok {
		reconciler.SetSpaceID(ref.GetBlockStoreId())
	}
	reconciler.Mounts().SetCacheRoot(hostSandboxCacheRoot())
	reconciler.Mounts().SetImageSigners(declared.imageSigners)

	// Collect the forge controller factories the WorkerController starts via
	// LoadControllerWithConfig directives. Native builds add the OS image
	// factories.
	forgeFactories := []controller.Factory{
		cluster_controller.NewFactory(r.b),
		task_controller.NewFactory(r.b),
		pass_controller.NewFactory(r.b),
		exec_controller.NewFactory(r.b),
		forge_lib_docker.NewWorkerFactory(r.b, r.admission, r.host),
		forge_lib_skiffos.NewFactory(),
		forge_lib_skiffos_audit.NewFactory(),
		forge_lib_skiffos_update.NewFactory(),
		forge_lib_util_presence.NewFactory(r.b),
	}
	if r.sandboxRegistry != nil {
		if sa, ok := r.admission.(interface {
			SandboxAdmission() forge_lib_sandbox.Admission
		}); ok {
			sandboxFactory := forge_lib_sandbox.NewWorkerFactory(r.b, sa.SandboxAdmission(), r.sandboxRegistry, r.sandboxConsent)
			sandboxFactory.SetMountResolver(reconciler.Mounts())
			forgeFactories = append(forgeFactories, sandboxFactory)
		}
	}
	forgeFactories = append(forgeFactories, osImageFactories(r.b)...)

	// Register the forge and bridge factories on the bus.
	sr := static.NewResolver(append(forgeFactories, bridgeFactories...)...)
	resolverCtrl := resolver_ctrl.NewController(le, r.b, sr)
	resolverRelease, err := r.b.AddController(ctx, resolverCtrl, nil)
	if err != nil {
		return errors.Wrap(err, "add forge resolver controller")
	}
	defer resolverRelease()

	// Manage the forge WorkerController lifecycle so withdrawing capacity (for
	// example on host reclaim) stops controllers BEFORE withdrawing runtimes,
	// keeping running Executions unsettled rather than failed, and restarts the
	// controller cleanly when capacity returns.
	workerConf := worker_controller.NewConfig(r.engineID, r.objectKey, r.peerID, true)
	workerExited := make(chan error, 1)
	var workerRelease func()
	var workerStopping *atomic.Bool
	startWorkerCtrl := func() error {
		// Add one WorkerController instance and forward unexpected exits only.
		if workerRelease != nil {
			return nil
		}
		stopping := &atomic.Bool{}
		ctrl := worker_controller.NewController(le, r.b, workerConf)
		release, addErr := r.b.AddController(ctx, ctrl, func(exitErr error) {
			if stopping.Load() {
				return
			}
			select {
			case workerExited <- exitErr:
			default:
			}
		})
		if addErr != nil {
			return errors.Wrap(addErr, "add forge worker controller")
		}
		workerRelease = release
		workerStopping = stopping
		return nil
	}
	stopWorkerCtrl := func() {
		// Mark the stop intentional before releasing so Execute stays alive.
		if workerRelease == nil {
			return
		}
		workerStopping.Store(true)
		workerRelease()
		workerRelease = nil
		workerStopping = nil
	}
	defer stopWorkerCtrl()
	if declared.declaration != nil || !device_reclaim.ReadHold(device_reclaim.DefaultHoldPath()).Held {
		if err := startWorkerCtrl(); err != nil {
			return err
		}
	}

	// Start the kept spacewave/sandbox reconciler beside WorkerController so
	// SandboxViewer Boot, Snapshot, Restore, and Stop ops drive host runtimes.
	reconcileCtx, cancelReconcile := context.WithCancel(ctx)
	reconcileDone := make(chan struct{})
	go func() {
		defer close(reconcileDone)
		reconciler.Run(reconcileCtx)
	}()
	defer func() {
		// Stop watching for new sandbox ops and tear down live sandboxes on exit.
		cancelReconcile()
		<-reconcileDone
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), forge_runtime.DefaultOwnerLeaseDuration/3)
		reconciler.Close(stopCtx)
		cancelStop()
	}()

	// Read declaration updates on the stream while the owner lease deadline drives renewal.
	type declarationUpdate struct {
		*workerDeclaration
		err error
	}
	updates := make(chan declarationUpdate, 1)
	done := make(chan struct{})
	watchDone = done
	go func() {
		defer close(done)
		for {
			next, err := watch.Recv()
			select {
			case updates <- declarationUpdate{workerDeclaration: next, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case exitErr := <-workerExited:
			if exitErr == nil {
				return nil
			}
			return errors.Wrap(exitErr, "forge worker controller")
		case update := <-updates:
			if update.err != nil {
				return errors.Wrap(update.err, "watch forge worker declaration")
			}
			reconciler.SetDeviceKey(update.deviceKey)
			reconciler.Mounts().SetImageSigners(update.imageSigners)
			if update.declaration == nil {
				// Stop Execution controllers BEFORE withdrawing runtimes and capacity
				// so interrupted jobs stay unsettled rather than marked failed.
				stopWorkerCtrl()
				if r.sandboxRegistry != nil {
					stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), forge_runtime.DefaultOwnerLeaseDuration/3)
					if stopErr := r.sandboxRegistry.StopAll(stopCtx); stopErr != nil {
						le.WithError(stopErr).Warn("stop sandboxes on worker withdrawal")
					}
					cancelStop()
				}
				if err := r.admission.ApplyDeclaration(ctx, update.deviceKey, nil); err != nil {
					if !logHeldStop(le, err) {
						return err
					}
				}
				reconciler.NotifyDeclarationChanged()
				continue
			}
			if err := r.admission.ApplyDeclaration(ctx, update.deviceKey, update.declaration); err != nil {
				if !logHeldStop(le, err) {
					return err
				}
			}
			if err := startWorkerCtrl(); err != nil {
				return err
			}
			reconciler.NotifyDeclarationChanged()
		case err := <-renewErr:
			if !logHeldStop(le, err) {
				return errors.Wrap(err, "renew worker claim")
			}
		}
	}
}

// logHeldStop logs err and returns true when it only reports runtimes that the
// Worker has not stopped, which end no Worker execution.
func logHeldStop(le *logrus.Entry, err error) bool {
	switch {
	case errors.Is(err, ErrWorkerStopPending):
		le.WithError(err).Warn("Worker runtime stop pending; retaining capacity claim")
	case errors.Is(err, ErrWorkerStopDenied):
		le.WithError(err).Warn("Worker cannot stop some runtimes; admitting work with the capacity left")
	default:
		return false
	}
	return true
}

// _ is a type assertion.
var _ s4wave_process.SRPCPersistentExecutionServiceServer = (*forgeWorkerResource)(nil)
