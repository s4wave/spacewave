// Package device_flowgraph runs the Flowgraph nodes placed on this Device.
package device_flowgraph

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// Reconciler runs the Flowgraph nodes placed on one Device. It runs each pass
// as a World view, rerun when a change touches the World state the pass read
// or when the DevicePolicy for the allowed node types or another outside
// source changes. It compiles each allowed node through its node type, applies
// the compiled entries as one ConfigSet on the Device Session's bus, and writes each node's
// state into the Device object. A node that fails shows as rejected with its
// error while the other nodes keep running. Device reports preserve independently
// written labels.
type Reconciler struct {
	// le reports reconciliation failures.
	le *logrus.Entry
	// b is the root bus node types resolve on. The ConfigSet applies on the Device
	// Session's bus, which the Session transport looked up on b publishes.
	b bus.Bus
	// engine is the World engine of the Space holding the Device, wrapped so
	// every transaction a pass opens records its reads into the pass's view.
	engine world.Engine
	// engineID is the ID of engine on the bus.
	engineID string
	// spaceID is the shared object ID of the Space holding the Device.
	spaceID string
	// policy supplies the allowed node types.
	policy *device_policy.PolicyStore
	// forgeWorker receives the declaration of the accepted forge-worker node and
	// supplies the host reclaim hold.
	forgeWorker *ForgeWorkerWatch
	// deviceKey is the object key of this daemon's Device.
	deviceKey string
	// peerID is the peer ID of this daemon's Device.
	peerID string
	// hold keeps the daemon alive and returns its release. The Reconciler
	// holds while it runs at least one node, since a node serves with no
	// client attached.
	hold func() func()
	// release releases the hold, or is nil while no node runs.
	release func()

	// now supplies the lease clock.
	now func() time.Time
	// interactiveLock reports whether an interactive desktop session currently
	// pauses background fill on this Device.
	interactiveLock func() (bool, string)
	// atFunc schedules a lease deadline and returns its cancellation.
	atFunc func(time.Time, func()) func()
	// onPlacementSweep, when set, runs after each placement index sweep that
	// succeeds. Tests use it to observe the backfill.
	onPlacementSweep func()
	// capacities lists the Worker leases each pass checks, reading again only
	// the records that changed. Only the pass uses it.
	capacities forge_runtime.WorkerCapacities
	// nextExpiry is the earliest lease deadline read by the current pass.
	nextExpiry time.Time
	// statusWaits holds the change channel of each node status the current
	// pass read.
	statusWaits []<-chan struct{}

	// mtx guards endWake.
	mtx sync.Mutex
	// endWake ends the running pass's wake context, rerunning the view, or is
	// nil before the first pass.
	endWake context.CancelFunc
	// types holds the lookup of each node type in use.
	types *nodeTypes
	// applier applies the compiled entries.
	applier *configApplier
	// trials tracks device-local trial revisions and accepted rollback snapshots.
	trials *TrialGuard
}

// NewReconciler constructs a Reconciler for the Device at deviceKey with the
// given peer ID. engineID is the ID of engine on the bus, and spaceID is the
// shared object ID of the Space engine holds. The Reconciler calls hold while
// a node runs and calls the release hold returns once no node runs.
func NewReconciler(
	le *logrus.Entry,
	b bus.Bus,
	engine world.Engine,
	engineID, spaceID string,
	policy *device_policy.PolicyStore,
	forgeWorker *ForgeWorkerWatch,
	deviceKey, peerID string,
	hold func() func(),
) *Reconciler {
	// Initialize the Reconciler with default wall clock, node type lookups, and trial guard.
	r := &Reconciler{
		now:             time.Now,
		interactiveLock: device_policy.DesktopHostLocked,
		atFunc: func(deadline time.Time, f func()) func() {
			timer := time.AfterFunc(max(0, time.Until(deadline)), f)
			return func() { timer.Stop() }
		},
		le:          le,
		b:           b,
		engine:      world.NewReadTrackingEngine(engine),
		engineID:    engineID,
		spaceID:     spaceID,
		policy:      policy,
		forgeWorker: forgeWorker,
		deviceKey:   deviceKey,
		peerID:      peerID,
		hold:        hold,
	}
	r.types = newNodeTypes(b, engineID, r.notify)
	r.applier = newConfigApplier(b, r.notify)
	r.trials = NewTrialGuard()
	return r
}

// Run reconciles until ctx ends, then releases every node's configs and
// withdraws the Forge Worker declaration.
func (r *Reconciler) Run(ctx context.Context) error {
	// Release the lookups, the configs, the hold, and the declaration on every
	// exit, so the plugin drains the Worker with the nodes.
	defer r.types.Release()
	defer r.applier.Release()
	defer r.setHeld(false)
	defer r.forgeWorker.Set(r.engineID, r.deviceKey, nil, nil)

	// Follow the Device Session's transport, which hosts the node controllers.
	sessionPeerID, err := peer.IDB58Decode(r.peerID)
	if err != nil {
		return errors.Wrap(err, "parse device peer id")
	}
	if err := r.applier.Watch(ctx, sessionPeerID); err != nil {
		return err
	}

	// Watch the policy, the host reclaim hold and any configured desktop lock
	// file, reconciling on change.
	eg, egCtx := errgroup.WithContext(ctx)
	eg.Go(func() error { return r.watchPolicy(egCtx) })
	eg.Go(func() error { return r.watchDesktopLockFile(egCtx) })
	eg.Go(func() error { return r.watchHold(egCtx) })
	eg.Go(func() error { return r.reconcileLoop(egCtx) })
	eg.Go(func() error { return r.backfillPlacementIndex(egCtx) })
	if err := eg.Wait(); ctx.Err() == nil {
		return err
	}
	return nil
}

// reconcileLoop runs each pass as a World view. The view reruns when a change
// touches the World state the pass read, or when an outside source ends the
// pass's wake: the policy, the desktop lock file, the node types, the applied
// configs, a node status the pass read, or its earliest lease deadline.
func (r *Reconciler) reconcileLoop(ctx context.Context) error {
	// End the last pass's outside watches when the loop exits.
	defer r.endPass()

	// Reconcile on the first evaluation and each relevant rerun.
	return world.WatchView(ctx, r.engine, func(viewCtx context.Context, _ world.WorldState) error {
		// Start the pass's wake before reading, so an outside change from
		// here on reruns the view, and stop the last pass's watches.
		wake, end := r.beginPass(ctx)
		world.RerunOn(viewCtx, wake)
		r.nextExpiry = time.Time{}
		r.statusWaits = nil

		// Reconcile, recording every transaction the pass opens.
		seqno, err := r.engine.GetSeqno(viewCtx)
		if err != nil {
			return err
		}
		err = r.reconcile(viewCtx)
		switch {
		case err == nil || ctx.Err() != nil:
		case errors.Is(err, world.ErrObjectNotFound):
			// The Device object arrives with a later World change.
			r.le.WithError(err).Debug("device object not available for flowgraph nodes")
		default:
			// Retry after any World change, since the pass may have
			// stopped before reading what would fix the error.
			r.le.WithError(err).Warn("failed to reconcile flowgraph nodes")
			go func() {
				if _, err := r.engine.WaitSeqno(wake, seqno+1); err == nil {
					end()
				}
			}()
		}

		// Rerun when a node status the pass read changes or its earliest
		// lease deadline passes.
		if len(r.statusWaits) != 0 {
			waits := r.statusWaits
			go func() {
				if broadcast.WaitAny(wake, waits...) == nil {
					end()
				}
			}()
		}
		if !r.nextExpiry.IsZero() {
			stopTimer := r.atFunc(r.nextExpiry, end)
			context.AfterFunc(wake, stopTimer)
		}
		return nil
	})
}

// beginPass ends the last pass's wake and starts the next one. The returned
// context ends when an outside source or the pass's own watches rerun the
// view, or when the next pass begins.
func (r *Reconciler) beginPass(ctx context.Context) (context.Context, context.CancelFunc) {
	// Publish the new wake so notify ends it from now on.
	wake, end := context.WithCancel(ctx)
	r.mtx.Lock()
	prev := r.endWake
	r.endWake = end
	r.mtx.Unlock()

	// Stop the last pass's status, lease and retry watches.
	if prev != nil {
		prev()
	}
	return wake, end
}

// endPass ends the running pass's wake and its watches.
func (r *Reconciler) endPass() {
	// Take the wake so a late notify finds none.
	r.mtx.Lock()
	end := r.endWake
	r.endWake = nil
	r.mtx.Unlock()

	// Stop the pass's status, lease and retry watches.
	if end != nil {
		end()
	}
}

// notify reruns the view for a change outside the World. A notify before the
// first pass needs nothing, since that pass reads the current state.
func (r *Reconciler) notify() {
	r.mtx.Lock()
	end := r.endWake
	r.mtx.Unlock()
	if end != nil {
		end()
	}
}

// watchPolicy schedules a reconcile for the current policy and for every
// change.
func (r *Reconciler) watchPolicy(ctx context.Context) error {
	var last *device_policy.DevicePolicy
	for {
		policy, err := r.policy.WaitChange(ctx, last)
		if err != nil {
			return err
		}
		last = policy
		r.notify()
	}
}

// watchHold schedules a reconcile after every change of the host reclaim hold.
func (r *Reconciler) watchHold(ctx context.Context) error {
	last := r.forgeWorker.Hold()
	for {
		// A change before this wait also ends the pass that read the old hold.
		hold, err := r.forgeWorker.WaitHold(ctx, last)
		if err != nil {
			return err
		}
		last = hold
		r.notify()
	}
}

// reconcile brings the running nodes and the Device object to the placed nodes
// the policy allows. Run in a view, it records the World state it reads there.
// Workers get the host reclaim hold from forgeWorker itself, so a pass that
// fails cannot keep it from them.
func (r *Reconciler) reconcile(ctx context.Context) error {
	// Read the hold before anything that may fail or claim work.
	held := r.forgeWorker.Hold().Held

	// Compile the placed nodes, then run every accepted node's entries together.
	entries, reports, err := r.compilePlaced(ctx)
	if err != nil {
		// Even when the Space is unreachable, restore any expired local trial.
		if restored := r.trials.RollbackExpired(r.now()); len(restored) > 0 {
			merged := make(map[string]config.Config)
			for _, gEntries := range restored {
				maps.Copy(merged, gEntries)
			}
			_ = r.applier.Apply(ctx, merged)
		}
		return err
	}
	if err := r.applier.Apply(ctx, entries); err != nil {
		return err
	}
	r.setHeld(len(entries) != 0)

	// Give the Worker the declaration of the accepted node.
	signers := r.policy.Snapshot().LaunchApprovalFor(r.spaceID).GetImageSignerIds()
	declaration := acceptedForgeWorker(reports)
	r.forgeWorker.Set(r.engineID, r.deviceKey, declaration, signers)

	// Publish the observed node states before claiming eligible standing work,
	// which a held computer leaves to others.
	if err := r.project(ctx, reports); err != nil {
		return err
	}
	if held {
		return nil
	}
	return r.claimRequirements(ctx, declaration)
}

// compilePlaced compiles each node placed on this Device from one World
// snapshot. It returns the entries of the
// accepted nodes by ConfigSet key and a report for every node.
func (r *Reconciler) compilePlaced(ctx context.Context) (map[string]config.Config, []*nodeReport, error) {
	// Read the nodes placed on this Device.
	ws, err := r.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, nil, errors.Wrap(err, "new transaction")
	}
	defer ws.Discard()
	placed, err := readPlacedNodes(ctx, ws, r.engineID, r.spaceID, r.deviceKey, r.peerID)
	if err != nil {
		return nil, nil, err
	}

	// Look up the types of the allowed nodes, and give each node the Space's
	// launch approval from the same policy snapshot.
	pass := &compilePass{
		policy:  r.policy.Snapshot(),
		entries: make(map[string]config.Config),
		claims:  make(map[string]string),
	}
	approval := pass.policy.LaunchApprovalFor(r.spaceID)
	wanted := make(map[string]struct{})
	for _, node := range placed {
		node.LaunchApproval = approval
		if pass.policy.PermitsNodeType(node.Node.GetTypeId()) {
			wanted[node.Node.GetTypeId()] = struct{}{}
		}
	}
	if err := r.types.Hold(ctx, wanted); err != nil {
		return nil, nil, err
	}

	// Compile each node in order, grouping each node's entries under its
	// Flowgraph, since a trial revision guards one Flowgraph's entries.
	reports := make([]*nodeReport, len(placed))
	byGraph := make(map[string]map[string]config.Config)
	for i, node := range placed {
		reports[i] = r.compile(ctx, ws, node, pass)
		fgEntries := byGraph[node.FlowgraphKey]
		if fgEntries == nil {
			fgEntries = make(map[string]config.Config)
			byGraph[node.FlowgraphKey] = fgEntries
		}
		for _, key := range reports[i].keys {
			fgEntries[key] = pass.entries[key]
		}
	}

	// Run each Flowgraph's entries, or its last accepted entries while an
	// expired trial rolls back.
	effective := make(map[string]config.Config, len(pass.entries))
	for fgKey, fgEntries := range byGraph {
		var trial *s4wave_flowgraph.FlowgraphTrial
		if snap, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, fgKey); err == nil {
			trial = snap.GetState().GetTrial()
		}
		chosen, deadline, _ := r.trials.Evaluate(fgKey, trial, fgEntries, r.now())
		maps.Copy(effective, chosen)
		if !deadline.IsZero() && (r.nextExpiry.IsZero() || deadline.Before(r.nextExpiry)) {
			r.nextExpiry = deadline
		}
	}
	return effective, reports, nil
}

// acceptedForgeWorker returns the declaration of the accepted forge-worker node,
// or nil when no such node is accepted. Only an accepted node has a shown
// capability, and a Device keeps one Forge Worker, so at most one report
// carries a declaration.
func acceptedForgeWorker(reports []*nodeReport) *s4wave_device.ForgeWorkerDeclaration {
	for _, report := range reports {
		if declaration := report.shown.GetWorkerDeclaration(); declaration.SizeVT() != 0 {
			return declaration
		}
	}
	return nil
}

// setHeld holds the daemon while held is true and releases it otherwise.
func (r *Reconciler) setHeld(held bool) {
	switch {
	case held && r.release == nil:
		r.release = r.hold()
	case !held && r.release != nil:
		r.release()
		r.release = nil
	}
}

// project writes the state of each reported node and daemon-authored fill
// readiness into the Device object, replacing Flowgraph node capabilities while
// preserving every other capability and status field. It opens a write
// transaction only when the Device differs, and none for a retired Device.
func (r *Reconciler) project(ctx context.Context, reports []*nodeReport) error {
	// Compare against the current Device first, since most wakes change nothing.
	policy := r.policy.Snapshot()
	current, activeDepth, err := r.readDeviceProjectionInputs(ctx, policy, reports)
	if err != nil {
		return err
	}

	// Leave a retired Device's record alone.
	if current.GetSetupState() == s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_REVOKED {
		return nil
	}

	// Stop when the record already says all of it.
	wantCaps := r.nextCapabilities(current, reports)
	wantReadiness := r.nextFillReadiness(policy, current, activeDepth)
	if slices.EqualFunc(wantCaps, current.GetCapabilities(), (*s4wave_device.DeviceCapability).EqualVT) &&
		s4wave_device.SameFillReadiness(current.GetLastStatus().GetFillReadiness(), wantReadiness) {
		return nil
	}

	// Open the write transaction and reload live Device state.
	tx, err := r.engine.NewTransaction(ctx, true)
	if err != nil {
		return errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()
	obj, device, err := r.loadDevice(ctx, tx)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}

	// Recompute capabilities and apply the read-pass fill readiness without
	// scanning inside the write transaction.
	next := device.CloneVT()
	next.Capabilities = r.nextCapabilities(device, reports)
	capsSame := slices.EqualFunc(next.Capabilities, device.Capabilities, (*s4wave_device.DeviceCapability).EqualVT)
	readinessSame := s4wave_device.SameFillReadiness(device.GetLastStatus().GetFillReadiness(), wantReadiness)
	if capsSame && readinessSame {
		return nil
	}

	// Apply changed fill readiness and validate the resulting Device record.
	if !readinessSame {
		if next.LastStatus == nil {
			next.LastStatus = &s4wave_device.DeviceStatus{
				Liveness:   s4wave_device.DeviceLiveness_DEVICE_LIVENESS_UNKNOWN,
				ObservedAt: timestamppb.New(r.now()),
			}
		}
		next.LastStatus.FillReadiness = wantReadiness
	}
	next.UpdatedAt = timestamppb.New(r.now())
	if err := next.Validate(); err != nil {
		return err
	}

	// Write the Device block and commit.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		return nil
	})
	if err != nil {
		return errors.Wrap(err, "write device block")
	}
	return errors.Wrap(tx.Commit(ctx), "commit")
}

// nextFillReadiness computes the daemon-authored fill readiness to project onto
// device, returning nil whenever daemon-local policy disables fill.
func (r *Reconciler) nextFillReadiness(
	policy *device_policy.DevicePolicy,
	_ *s4wave_device.Device,
	activeDepth uint32,
) *s4wave_device.DeviceFillReadiness {
	// Clear fill readiness whenever daemon-local policy disables fill or the
	// computer is held by its owner.
	if !policy.FillEnabled() || r.forgeWorker.Hold().Held {
		return nil
	}

	// Pause fill while an interactive desktop session runs.
	interactiveActive := false
	if r.interactiveLock != nil {
		interactiveActive, _ = r.interactiveLock()
	}
	return s4wave_device.FillReadinessFromPolicy(
		true,
		policy.EffectiveMaxFillQueueDepth(),
		activeDepth,
		interactiveActive,
	)
}

// readDeviceProjectionInputs reads this daemon's Device and, when fill is
// enabled, its O(1) WorkerCapacity active reservation count inside one read tx.
func (r *Reconciler) readDeviceProjectionInputs(
	ctx context.Context,
	policy *device_policy.DevicePolicy,
	reports []*nodeReport,
) (*s4wave_device.Device, uint32, error) {
	// Open a discarded read transaction, tracked by the running view.
	tx, err := r.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, 0, errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()

	// Load the Device and O(1) active runtime reservation count from the tracked snapshot.
	obj, device, err := r.loadDevice(ctx, tx)
	world.ReleaseObjectState(obj)
	if err != nil {
		return nil, 0, err
	}
	depth, err := r.readActiveWorkerDepth(ctx, tx, policy, device, reports)
	return device, depth, err
}

// readActiveWorkerDepth returns the O(1) live runtime reservation count when
// daemon-local fill is enabled on this Device.
func (r *Reconciler) readActiveWorkerDepth(
	ctx context.Context,
	ws world.WorldState,
	policy *device_policy.DevicePolicy,
	device *s4wave_device.Device,
	reports []*nodeReport,
) (uint32, error) {
	// Skip WorkerCapacity lookup whenever daemon-local policy disables fill.
	if !policy.FillEnabled() {
		return 0, nil
	}
	workerKey := acceptedForgeWorker(reports).GetWorkerObjectKey()
	if workerKey == "" {
		workerKey = forge_runtime.ForgeWorkerObjectKey(device.FindCapabilityByKind(s4wave_device.DeviceCapabilityKindForgeWorker))
	}
	return forge_runtime.ActiveWorkerQueueDepth(ctx, ws, workerKey)
}

// nextCapabilities returns the capabilities of device with its Flowgraph node
// capabilities replaced by the reports.
func (r *Reconciler) nextCapabilities(device *s4wave_device.Device, reports []*nodeReport) []*s4wave_device.DeviceCapability {
	capabilities := slices.DeleteFunc(slices.Clone(device.GetCapabilities()), func(capability *s4wave_device.DeviceCapability) bool {
		return s4wave_flowgraph.IsNodeCapabilityID(capability.GetId())
	})
	for _, report := range reports {
		capabilities = append(capabilities, report.capability(r.applier, &r.statusWaits))
	}
	return capabilities
}

// loadDevice loads this daemon's Device object from tx and requires it to be
// this daemon's. The caller releases the returned object state.
func (r *Reconciler) loadDevice(ctx context.Context, tx world.WorldState) (world.ObjectState, *s4wave_device.Device, error) {
	// Find the Device object.
	obj, found, err := tx.GetObject(ctx, r.deviceKey)
	if err != nil {
		return obj, nil, errors.Wrap(err, "get device object")
	}
	if !found {
		return obj, nil, world.ErrObjectNotFound
	}

	// Read the Device and require it to belong to this daemon.
	device, err := readDevice(ctx, obj)
	if err != nil {
		return obj, nil, errors.Wrap(err, "read device block")
	}
	if device.GetPeerId() != r.peerID {
		return obj, nil, errors.New("device object peer_id does not match this daemon")
	}
	return obj, device, nil
}

// compilePass is the state shared by the nodes compiled in one reconcile.
type compilePass struct {
	// policy is the Device policy snapshot the pass admits node types by.
	policy *device_policy.DevicePolicy
	// entries contains the entries of the accepted nodes by ConfigSet key.
	entries map[string]config.Config
	// claims contains the Flowgraph key and node ID of the node that shows each
	// capability kind and checkout root name, keyed by kind and name.
	claims map[string]string
}

// compile compiles node into the pass's entries, keyed by their ConfigSet key.
// It reports the node rejected, and adds no entries, when its type is not
// allowed, its compile fails, it emits a config ID its type did not declare, its
// capability is refused, or an earlier node already shows the same capability.
func (r *Reconciler) compile(
	ctx context.Context,
	ws world.WorldState,
	node *s4wave_flowgraph.PlacedFlowgraphNode,
	pass *compilePass,
) *nodeReport {
	// Reject a node whose type the policy does not allow.
	report := &nodeReport{node: node}
	typeID := node.Node.GetTypeId()
	if !pass.policy.PermitsNodeType(typeID) {
		report.err = errors.Errorf("node type %q is not allowed by the Device policy", typeID)
		return report
	}

	// Reject a node bound to an object another node holds.
	if err := s4wave_flowgraph.CheckControl(ctx, ws, node.FlowgraphKey, node.NodeID, node.Node); err != nil {
		report.err = err
		return report
	}

	// Wait for a controller to supply the type.
	report.nodeType = r.types.Get(typeID)
	if report.nodeType == nil {
		return report
	}
	compiled, err := report.nodeType.Compile(ctx, node)
	if err != nil {
		report.err = errors.Wrap(err, "compile node")
		return report
	}
	declared := make(map[string]struct{})
	for _, id := range report.nodeType.GetConfigIDs() {
		declared[id] = struct{}{}
	}
	for name, conf := range compiled {
		if _, ok := declared[conf.GetConfigID()]; !ok {
			report.err = errors.Errorf("entry %q has undeclared config ID %q", name, conf.GetConfigID())
			return report
		}
	}

	// Show the capability the node type supplies, once no earlier node shows it.
	if source, ok := report.nodeType.(s4wave_flowgraph.FlowgraphNodeCapability); ok {
		shown, err := source.GetCapability(ctx, ws, node)
		if err != nil {
			report.err = errors.Wrap(err, "get node capability")
			return report
		}
		claim := shown.ClaimKey()
		if kept, ok := pass.claims[claim]; ok {
			report.err = errors.Errorf("%s is already provided by node %s", shown.GetLabel(), kept)
			return report
		}
		pass.claims[claim] = node.FlowgraphKey + "/" + node.NodeID
		report.shown = shown
	}

	// Name each entry for its Space, Flowgraph, node and entry, so nodes of
	// different Flowgraphs, and the Reconcilers of different Spaces sharing
	// this bus, never collide.
	for name, conf := range compiled {
		key := r.spaceID + "/" + node.FlowgraphKey + "/" + node.NodeID + "/" + name
		pass.entries[key] = conf
		report.keys = append(report.keys, key)
	}
	slices.Sort(report.keys)
	return report
}
