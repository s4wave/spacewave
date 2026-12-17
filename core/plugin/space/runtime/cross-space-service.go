package plugin_space_runtime

import (
	"context"
	"strings"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/core/sobject"
	space "github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/world"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// crossSpaceBridgeControllerID is the controller ID of the per-generation
// CrossSpaceBridge host service.
const crossSpaceBridgeControllerID = "plugin/space/runtime/cross-space-bridge"

// crossSpaceBridgeService serves CrossSpaceBridgeService to the generation's
// plugins as the root of a Resource client under
// s4wave_space_bridge.CrossSpaceBridgeServiceID.
//
// It owns one DevicePolicy watcher (via PolicyStore.WaitChange), one
// crossSpaceLeaseTable (CrossSpaceLease.tla), and one refcounted
// crossSpaceTargetRegistry for this Space generation.
type crossSpaceBridgeService struct {
	// le is the logger.
	le *logrus.Entry
	// parent is the daemon bus where PolicyStore and target Spaces live.
	parent bus.Bus
	// source is the fixed SpaceAddress of this Space generation.
	source *device_policy.SpaceAddress
	// policyStore optionally supplies the PolicyStore directly (used in tests);
	// when nil, Execute looks up PolicyStore on parent.
	policyStore *device_policy.PolicyStore
	// observer optionally overrides target observation (used in tests).
	observer crossSpaceTargetObserver

	// table is the single per-generation revocation lease table.
	table *crossSpaceLeaseTable

	// targetsMtx guards execCtx, targets, and grantedReleases.
	targetsMtx sync.Mutex
	// execCtx is the generation's Execute lifecycle context, or nil before Execute.
	execCtx context.Context
	// targets holds the refcounted target observers for this generation.
	targets *crossSpaceTargetRegistry
	// grantedReleases holds release functions for targets referenced by current
	// DevicePolicy grants for this source Space.
	grantedReleases map[string]func()
}

// newCrossSpaceBridgeService constructs the per-generation CrossSpaceBridge
// controller for the Space whose engine ID is engineID.
func newCrossSpaceBridgeService(
	le *logrus.Entry,
	parent bus.Bus,
	source *device_policy.SpaceAddress,
	policyStore *device_policy.PolicyStore,
	observer crossSpaceTargetObserver,
) *crossSpaceBridgeService {
	var initial *device_policy.DevicePolicy
	if policyStore != nil {
		initial = policyStore.Snapshot()
	}
	return &crossSpaceBridgeService{
		le:              le,
		parent:          parent,
		source:          source.CloneVT(),
		policyStore:     policyStore,
		observer:        observer,
		table:           newCrossSpaceLeaseTable(source, initial),
		grantedReleases: make(map[string]func()),
	}
}

// GetControllerInfo returns controller metadata.
func (*crossSpaceBridgeService) GetControllerInfo() *controller.Info {
	return controller.NewInfo(crossSpaceBridgeControllerID, Version, "CrossSpaceBridge host service for Space plugins")
}

// Execute watches DevicePolicy changes via PolicyStore.WaitChange and keeps
// granted target Space observers synchronized until ctx ends.
func (s *crossSpaceBridgeService) Execute(ctx context.Context) error {
	// Initialize the refcounted target registry for this generation.
	obs := s.observer
	if obs == nil {
		obs = newBusTargetObserver(s.le, s.parent)
	}
	reg := newCrossSpaceTargetRegistry(ctx, s.table, obs)
	s.targetsMtx.Lock()
	s.execCtx = ctx
	s.targets = reg
	s.targetsMtx.Unlock()
	defer func() {
		s.releaseAllGrantedTargets()
		reg.close()
	}()

	// Resolve the daemon's PolicyStore when not injected directly. Wait until
	// the StoreController is published so startup ordering never freezes empty.
	store := s.policyStore
	if store == nil && s.parent != nil {
		lookedUp, ref, err := device_policy.ExLookupPolicyStore(ctx, s.parent, false)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if ref != nil {
			defer ref.Release()
		}
		store = lookedUp
	}

	// Reconcile the initial snapshot and wait for policy reloads without polling.
	if store == nil {
		s.reconcileGrantedTargets()
		<-ctx.Done()
		return nil
	}
	var last *device_policy.DevicePolicy
	for {
		next, err := store.WaitChange(ctx, last)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		last = next
		s.table.reconcilePolicy(next)
		s.reconcileGrantedTargets()
	}
}

// reconcileGrantedTargets retains a target observer for every target Space
// referenced by a current grant for this source Space and releases dropped ones.
func (s *crossSpaceBridgeService) reconcileGrantedTargets() {
	// Snapshot the desired set of granted targets.
	desired := make(map[string]*device_policy.SpaceAddress)
	for _, target := range s.table.grantedTargets() {
		desired[spaceAddressKey(target)] = target
	}

	// Retain newly granted targets and release targets no longer granted.
	s.targetsMtx.Lock()
	reg := s.targets
	if reg == nil {
		s.targetsMtx.Unlock()
		return
	}
	var toRelease []func()
	for key, rel := range s.grantedReleases {
		if _, keep := desired[key]; !keep {
			toRelease = append(toRelease, rel)
			delete(s.grantedReleases, key)
		}
	}
	var toRetain []*device_policy.SpaceAddress
	for key, target := range desired {
		if _, exists := s.grantedReleases[key]; !exists {
			toRetain = append(toRetain, target)
		}
	}
	s.targetsMtx.Unlock()

	// Release dropped target observers and retain newly granted ones outside lock.
	for _, rel := range toRelease {
		rel()
	}
	for _, target := range toRetain {
		rel := reg.retain(target)
		key := spaceAddressKey(target)
		s.targetsMtx.Lock()
		if s.targets == reg {
			if existing, ok := s.grantedReleases[key]; ok {
				s.targetsMtx.Unlock()
				existing()
				rel()
				continue
			}
			s.grantedReleases[key] = rel
		} else {
			s.targetsMtx.Unlock()
			rel()
			continue
		}
		s.targetsMtx.Unlock()
	}
}

// releaseAllGrantedTargets releases every target observer retained for grants.
func (s *crossSpaceBridgeService) releaseAllGrantedTargets() {
	// Detach every grant-retained release under lock before invoking them.
	s.targetsMtx.Lock()
	releases := make([]func(), 0, len(s.grantedReleases))
	for key, rel := range s.grantedReleases {
		releases = append(releases, rel)
		delete(s.grantedReleases, key)
	}
	s.targetsMtx.Unlock()
	for _, rel := range releases {
		rel()
	}
}

// HandleDirective serves CrossSpaceBridgeService to a plugin's lookup of
// CrossSpaceBridgeServiceID, deriving plugin identity from LookupRpcServerID.
func (s *crossSpaceBridgeService) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Match a lookup of CrossSpaceBridgeServiceID.
	d, ok := di.GetDirective().(bifrost_rpc.LookupRpcService)
	if !ok || d.LookupRpcServiceID() != s4wave_space_bridge.CrossSpaceBridgeServiceID {
		return nil, nil
	}

	// Derive calling plugin identity from the host-recorded server ID.
	pluginID, ok := strings.CutPrefix(d.LookupRpcServerID(), bldr_plugin.PluginServerIDPrefix)
	if !ok || pluginID == "" {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
		return s.resolve(ctx, handler, pluginID)
	}), nil)
}

// resolve serves CrossSpaceBridgeService as the root Resource of a
// ResourceServer for pluginID until the lookup ends.
func (s *crossSpaceBridgeService) resolve(ctx context.Context, handler directive.ResolverHandler, pluginID string) error {
	// Register CrossSpaceBridgeService on the plugin's root Resource mux.
	rootMux := srpc.NewMux()
	endpoint := &crossSpaceBridgePluginEndpoint{
		svc:      s,
		pluginID: pluginID,
	}
	if err := s4wave_space_bridge.SRPCRegisterCrossSpaceBridgeService(rootMux, endpoint); err != nil {
		return err
	}
	server := resource_server.NewResourceServer(rootMux, crossSpaceBridgeControllerID)

	// Wrap the Resource server under CrossSpaceBridgeServiceID.
	mux := srpc.NewMux()
	if err := mux.Register(resource.NewSRPCResourceServiceHandler(server, s4wave_space_bridge.CrossSpaceBridgeServiceID)); err != nil {
		return err
	}

	// Publish the service until the lookup ends.
	handler.AddValue(bifrost_rpc.LookupRpcServiceValue(mux))
	handler.MarkIdle(true)
	<-ctx.Done()
	return nil
}

// Close releases the controller.
func (*crossSpaceBridgeService) Close() error {
	return nil
}

// crossSpaceBridgePluginEndpoint binds one CrossSpaceBridgeService server to a
// host-authenticated calling pluginID within this Space generation.
type crossSpaceBridgePluginEndpoint struct {
	// svc is the generation's bridge controller.
	svc *crossSpaceBridgeService
	// pluginID is the host-derived calling plugin ID.
	pluginID string
}

// WatchReach streams reachability snapshots for requested (or all granted)
// targets whenever policy, mount state, or target SharedObject role changes.
// Only targets covered by a DevicePolicy grant are observed by the host;
// unbridged targets report UNBRIDGED without mounting anything.
func (e *crossSpaceBridgePluginEndpoint) WatchReach(
	req *s4wave_space_bridge.WatchReachRequest,
	strm s4wave_space_bridge.SRPCCrossSpaceBridgeService_WatchReachStream,
) error {
	// Validate any explicitly requested targets without retaining ungranted observers.
	ctx := strm.Context()
	requested := req.GetTargets()
	for _, target := range requested {
		if err := device_policy.ValidateSpaceAddress(target, "watch reach target"); err != nil {
			return err
		}
	}

	// Stream initial snapshot and push changed snapshots on every broadcast wake.
	var prev *s4wave_space_bridge.WatchReachResponse
	for {
		snap, rev, _ := e.svc.table.reachSnapshot(e.pluginID, requested)
		if prev == nil || !snap.EqualVT(prev) {
			if err := strm.Send(snap); err != nil {
				return err
			}
			prev = snap
		}
		if err := e.svc.table.waitChange(ctx, rev); err != nil {
			return err
		}
	}
}

// liveContext returns the generation Execute context when active, or Background.
func (s *crossSpaceBridgeService) liveContext() context.Context {
	// Read execCtx under lock and fall back to Background before Execute starts.
	s.targetsMtx.Lock()
	ctx := s.execCtx
	s.targetsMtx.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// OpenWorldView validates grant, target mount, and target role through the
// generation lease table and mounts a read-only type-scoped World Engine
// Resource bound to the lease lifetime.
func (e *crossSpaceBridgePluginEndpoint) OpenWorldView(
	ctx context.Context,
	req *s4wave_space_bridge.OpenWorldViewRequest,
) (*s4wave_space_bridge.OpenWorldViewResponse, error) {
	// Validate target address and obtain the Resource client context.
	target := req.GetTarget()
	if err := device_policy.ValidateSpaceAddress(target, "open world view target"); err != nil {
		return nil, err
	}
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Open a lease in the generation table bound to both leaseCtx and Resource revocation.
	leaseCtx, cancelLease := context.WithCancelCause(e.svc.liveContext())
	var hookMtx sync.Mutex
	var resID uint32
	var revoked bool
	onRevoke := func(code string) {
		// Cancel active watches immediately and release the mounted Resource if registered.
		cancelLease(s4wave_space_bridge.NewError(code, "cross-space world view lease ended: "+code))
		hookMtx.Lock()
		revoked = true
		id := resID
		hookMtx.Unlock()
		if id != 0 {
			_ = resourceCtx.ReleaseResource(id)
		}
	}
	leaseID, grant, err := e.svc.table.openWorldLease(e.pluginID, target, onRevoke)
	if err != nil {
		cancelLease(nil)
		return nil, err
	}

	// Resolve the target Space's World Engine ID and confirm parent bus availability.
	targetRef := sobject.NewSharedObjectRef(
		target.GetProviderId(),
		target.GetAccountId(),
		target.GetSpaceId(),
		target.GetSpaceId(),
	)
	targetEngineID := space.SpaceEngineId(targetRef)
	if e.svc.parent == nil {
		e.svc.table.closeLease(leaseID)
		cancelLease(nil)
		return nil, s4wave_space_bridge.NewError(
			s4wave_space_bridge.ErrCodeTargetUnmounted,
			"target Space World engine "+targetEngineID+" is unavailable",
		)
	}

	// Look up the target Space's World Engine on parent without blocking indefinitely.
	lookupCtx, stopLookup := context.WithCancel(ctx)
	stopLeaseForward := context.AfterFunc(leaseCtx, stopLookup)
	targetEngine, _, engineRef, err := world.ExLookupWorldEngine(lookupCtx, e.svc.parent, true, targetEngineID, nil)
	stopLeaseForward()
	stopLookup()
	if err != nil || targetEngine == nil {
		if engineRef != nil {
			engineRef.Release()
		}
		e.svc.table.closeLease(leaseID)
		cancelLease(nil)
		if leaseCtx.Err() != nil {
			return nil, context.Cause(leaseCtx)
		}
		return nil, s4wave_space_bridge.NewError(
			s4wave_space_bridge.ErrCodeTargetUnmounted,
			"target Space World engine "+targetEngineID+" is not mounted",
		)
	}

	// Wrap the target Engine in the read-only type-scoped membrane and mount it.
	scopedEngine := resource_world.NewReadScopedEngine(leaseCtx, targetEngine, grant.GetWorldRead())
	engRes := resource_world.NewMount(
		e.svc.le,
		e.svc.parent,
		nil,
		resource_world.WithReadOnlyScope(),
	).NewEngineResource(
		scopedEngine,
		&s4wave_world.EngineInfo{EngineId: targetEngineID},
	)
	var releaseOnce sync.Once
	releaseRes := func() {
		releaseOnce.Do(func() {
			engRes.Close()
			engineRef.Release()
			cancelLease(nil)
			e.svc.table.closeLease(leaseID)
		})
	}
	id, err := resourceCtx.AddResource(engRes.GetMux(), releaseRes)
	if err != nil {
		releaseRes()
		return nil, err
	}

	// Publish resID to the revocation hook, releasing immediately if already revoked.
	hookMtx.Lock()
	alreadyRevoked := revoked
	if !alreadyRevoked {
		resID = id
	}
	hookMtx.Unlock()
	if alreadyRevoked {
		_ = resourceCtx.ReleaseResource(id)
		return nil, context.Cause(leaseCtx)
	}
	return &s4wave_space_bridge.OpenWorldViewResponse{
		ResourceId: id,
		GrantId:    grant.GetGrantId(),
	}, nil
}

// OpenService validates target component ID, grant, target mount, and target
// role through the generation lease table. Phase 5 wires target plugin RPCs.
func (e *crossSpaceBridgePluginEndpoint) OpenService(
	strm s4wave_space_bridge.SRPCCrossSpaceBridgeService_OpenServiceStream,
) error {
	// Read the rpcstream init packet and validate the OpenServiceTarget.
	pkt, err := strm.Recv()
	if err != nil {
		return err
	}
	initPkt, ok := pkt.GetBody().(*rpcstream.RpcStreamPacket_Init)
	if !ok || initPkt.Init == nil {
		return errors.New("open service stream must start with rpcstream init packet")
	}
	target, err := s4wave_space_bridge.ParseOpenServiceTargetComponentID(initPkt.Init.GetComponentId())
	if err != nil {
		return err
	}

	// Check lease admission through the single lease table.
	leaseID, _, err := e.svc.table.openServiceLease(
		e.pluginID,
		target.GetTarget(),
		target.GetPluginId(),
		target.GetServiceId(),
		nil,
	)
	if err != nil {
		return err
	}
	e.svc.table.closeLease(leaseID)
	return errors.New("cross-space OpenService data path is not enabled yet")
}

// _ is a type assertion.
var _ controller.Controller = (*crossSpaceBridgeService)(nil)
var _ s4wave_space_bridge.SRPCCrossSpaceBridgeServiceServer = (*crossSpaceBridgePluginEndpoint)(nil)
