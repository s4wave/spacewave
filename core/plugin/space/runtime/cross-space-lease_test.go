//go:build !js

package plugin_space_runtime

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/sobject"
	space "github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"github.com/sirupsen/logrus"
)

// TestCrossSpaceLeaseTableTransitions exercises every state transition modeled
// in CrossSpaceLease.tla: grant narrow/wide, mount/unmount, role downgrade and
// restore, open lease, narrow cancellation vs preserved narrow lease, revoke
// cancellation, and clean consumer close.
func TestCrossSpaceLeaseTableTransitions(t *testing.T) {
	src := &device_policy.SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "cjs"}
	dst := &device_policy.SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "aperture"}

	// Start with no grant and unmounted target (Init): opening is UNBRIDGED.
	table := newCrossSpaceLeaseTable(src, nil)
	if _, _, err := table.openWorldLease("glados-core", dst, nil); s4wave_space_bridge.ErrorCode(err) != s4wave_space_bridge.ErrCodeUnbridged {
		t.Fatalf("open before grant = %v, want %s", err, s4wave_space_bridge.ErrCodeUnbridged)
	}

	// Grant wide scope while target is unmounted: opening reports TARGET_UNMOUNTED.
	wideGrant := &device_policy.CrossSpaceGrant{
		GrantId:  "cjs-to-aperture",
		Source:   src,
		PluginId: "glados-core",
		Target:   dst,
		WorldRead: []*device_policy.WorldReadScope{
			{TypeId: "glados/goal"},
			{TypeId: "glados/question"},
		},
		ServiceCall: []*device_policy.ServiceCallScope{
			{
				PluginId:  "glados-core",
				ServiceId: "glados.provider.RemoteProviderProxy",
				Params:    []*device_policy.ScopeParam{{Key: "provider", Value: "claude-code/default"}},
			},
		},
	}
	table.reconcilePolicy(&device_policy.DevicePolicy{Revision: 1, CrossSpaceGrant: []*device_policy.CrossSpaceGrant{wideGrant}})
	if _, _, err := table.openWorldLease("glados-core", dst, nil); s4wave_space_bridge.ErrorCode(err) != s4wave_space_bridge.ErrCodeTargetUnmounted {
		t.Fatalf("open before mount = %v, want %s", err, s4wave_space_bridge.ErrCodeTargetUnmounted)
	}

	// MountTarget with roleOK=true lets OpenLease succeed for both World and Service.
	table.setTargetState(dst, crossSpaceTargetState{mounted: true, roleOK: true})
	var wideEndCode string
	wideLeaseID, _, err := table.openWorldLease("glados-core", dst, func(code string) {
		wideEndCode = code
	})
	if err != nil {
		t.Fatalf("openWorldLease wide: %v", err)
	}
	var svcEndCode string
	svcLeaseID, _, err := table.openServiceLease("glados-core", dst, "glados-core", "glados.provider.RemoteProviderProxy", func(code string) {
		svcEndCode = code
	})
	if err != nil {
		t.Fatalf("openServiceLease: %v", err)
	}
	if table.activeLeaseCount() != 2 || !table.isLeaseOpen(wideLeaseID) || !table.isLeaseOpen(svcLeaseID) {
		t.Fatalf("active leases = %d, want 2 open", table.activeLeaseCount())
	}

	// NarrowGrant removes glados/question while keeping glados/goal and RemoteProviderProxy:
	// the wide World lease cancels immediately with cross-space/revoked, while the
	// unaffected service lease stays open.
	narrowGrant := &device_policy.CrossSpaceGrant{
		GrantId:   "cjs-to-aperture",
		Source:    src,
		PluginId:  "glados-core",
		Target:    dst,
		WorldRead: []*device_policy.WorldReadScope{{TypeId: "glados/goal"}},
		ServiceCall: []*device_policy.ServiceCallScope{
			{
				PluginId:  "glados-core",
				ServiceId: "glados.provider.RemoteProviderProxy",
				Params:    []*device_policy.ScopeParam{{Key: "provider", Value: "claude-code/default"}},
			},
		},
	}
	table.reconcilePolicy(&device_policy.DevicePolicy{Revision: 2, CrossSpaceGrant: []*device_policy.CrossSpaceGrant{narrowGrant}})
	if wideEndCode != s4wave_space_bridge.ErrCodeRevoked {
		t.Fatalf("wide lease end code after narrowing = %q, want %q", wideEndCode, s4wave_space_bridge.ErrCodeRevoked)
	}
	if svcEndCode != "" || table.activeLeaseCount() != 1 {
		t.Fatalf("unaffected service lease should remain open: endCode=%q active=%d", svcEndCode, table.activeLeaseCount())
	}
	_ = wideLeaseID

	// Open a narrow World lease, then DowngradeTargetRole cancels both open leases with target-denied.
	var narrowEndCode string
	if _, _, err := table.openWorldLease("glados-core", dst, func(code string) {
		narrowEndCode = code
	}); err != nil {
		t.Fatalf("openWorldLease narrow: %v", err)
	}
	table.setTargetState(dst, crossSpaceTargetState{mounted: true, roleOK: false, reason: "role dropped"})
	if narrowEndCode != s4wave_space_bridge.ErrCodeTargetDenied || svcEndCode != s4wave_space_bridge.ErrCodeTargetDenied {
		t.Fatalf("role downgrade end codes = (%q, %q), want %q", narrowEndCode, svcEndCode, s4wave_space_bridge.ErrCodeTargetDenied)
	}
	if table.activeLeaseCount() != 0 {
		t.Fatalf("active leases after role drop = %d, want 0", table.activeLeaseCount())
	}
	if _, _, err := table.openWorldLease("glados-core", dst, nil); s4wave_space_bridge.ErrorCode(err) != s4wave_space_bridge.ErrCodeTargetDenied {
		t.Fatalf("open during role drop = %v, want %s", err, s4wave_space_bridge.ErrCodeTargetDenied)
	}
	_ = svcLeaseID

	// RestoreTargetRole lets a new lease open, then UnmountTarget cancels it with target-unmounted.
	table.setTargetState(dst, crossSpaceTargetState{mounted: true, roleOK: true})
	var unmountEndCode string
	if _, _, err := table.openWorldLease("glados-core", dst, func(code string) {
		unmountEndCode = code
	}); err != nil {
		t.Fatalf("openWorldLease after restore: %v", err)
	}
	table.setTargetState(dst, crossSpaceTargetState{mounted: false, reason: "locked"})
	if unmountEndCode != s4wave_space_bridge.ErrCodeTargetUnmounted {
		t.Fatalf("unmount end code = %q, want %q", unmountEndCode, s4wave_space_bridge.ErrCodeTargetUnmounted)
	}

	// Remount, open two leases, CloseConsumer on one, and RevokeGrant on the other.
	table.setTargetState(dst, crossSpaceTargetState{mounted: true, roleOK: true})
	var closedCallbackCalled bool
	closedID, _, err := table.openWorldLease("glados-core", dst, func(string) {
		closedCallbackCalled = true
	})
	if err != nil {
		t.Fatalf("openWorldLease for CloseConsumer: %v", err)
	}
	table.closeLease(closedID)
	var revokedEndCode string
	if _, _, err := table.openWorldLease("glados-core", dst, func(code string) {
		revokedEndCode = code
	}); err != nil {
		t.Fatalf("openWorldLease for RevokeGrant: %v", err)
	}
	table.reconcilePolicy(&device_policy.DevicePolicy{Revision: 3})
	if closedCallbackCalled {
		t.Fatal("consumer-closed lease callback must not fire on later revoke")
	}
	if revokedEndCode != s4wave_space_bridge.ErrCodeRevoked {
		t.Fatalf("revoked end code = %q, want %q", revokedEndCode, s4wave_space_bridge.ErrCodeRevoked)
	}

	// Narrowing an unrestricted service grant (no params) to a param-restricted
	// grant must immediately revoke the open unrestricted service lease.
	unrestrictedGrant := &device_policy.CrossSpaceGrant{
		GrantId:  "cjs-to-aperture-unrestricted",
		Source:   src,
		PluginId: "glados-core",
		Target:   dst,
		ServiceCall: []*device_policy.ServiceCallScope{
			{PluginId: "glados-core", ServiceId: "glados.provider.RemoteProviderProxy"},
		},
	}
	table.reconcilePolicy(&device_policy.DevicePolicy{Revision: 4, CrossSpaceGrant: []*device_policy.CrossSpaceGrant{unrestrictedGrant}})
	var narrowedSvcCode string
	if _, _, err := table.openServiceLease("glados-core", dst, "glados-core", "glados.provider.RemoteProviderProxy", func(code string) {
		narrowedSvcCode = code
	}); err != nil {
		t.Fatalf("openServiceLease unrestricted: %v", err)
	}
	restrictedGrant := &device_policy.CrossSpaceGrant{
		GrantId:  "cjs-to-aperture-unrestricted",
		Source:   src,
		PluginId: "glados-core",
		Target:   dst,
		ServiceCall: []*device_policy.ServiceCallScope{
			{
				PluginId:  "glados-core",
				ServiceId: "glados.provider.RemoteProviderProxy",
				Params:    []*device_policy.ScopeParam{{Key: "provider", Value: "claude-code/default"}},
			},
		},
	}
	table.reconcilePolicy(&device_policy.DevicePolicy{Revision: 5, CrossSpaceGrant: []*device_policy.CrossSpaceGrant{restrictedGrant}})
	if narrowedSvcCode != s4wave_space_bridge.ErrCodeRevoked {
		t.Fatalf("unrestricted->restricted service lease end code = %q, want %q", narrowedSvcCode, s4wave_space_bridge.ErrCodeRevoked)
	}

	// Clearing cached target state on observer release prevents stale READY reuse.
	table.clearTargetState(dst)
	if _, _, err := table.openServiceLease("glados-core", dst, "glados-core", "glados.provider.RemoteProviderProxy", nil); s4wave_space_bridge.ErrorCode(err) != s4wave_space_bridge.ErrCodeTargetUnmounted {
		t.Fatalf("open after clearTargetState = %v, want %s", err, s4wave_space_bridge.ErrCodeTargetUnmounted)
	}
}

// TestCrossSpaceBridgeWatchReachLiveReload verifies end-to-end WatchReach over
// the per-generation host service: UNBRIDGED with CLI hint -> READY on live
// PolicyStore.Reload() -> TARGET_UNMOUNTED -> TARGET_DENIED -> READY -> UNBRIDGED
// with zero polling timers.
func TestCrossSpaceBridgeWatchReachLiveReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)

	// Build a real PolicyStore backed by a temp state root and a controllable target observer.
	stateRoot := t.TempDir()
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	src := &device_policy.SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "cjs"}
	dst := &device_policy.SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "aperture"}

	var obsMtx sync.Mutex
	targetState := crossSpaceTargetState{mounted: true, roleOK: true}
	var listeners []func(crossSpaceTargetState)
	var observerStarts int
	setTarget := func(st crossSpaceTargetState) {
		obsMtx.Lock()
		targetState = st
		cbs := slices.Clone(listeners)
		obsMtx.Unlock()
		for _, cb := range cbs {
			cb(st)
		}
	}
	observer := func(obsCtx context.Context, _ *device_policy.SpaceAddress, update func(crossSpaceTargetState)) {
		obsMtx.Lock()
		observerStarts++
		st := targetState
		listeners = append(listeners, update)
		obsMtx.Unlock()
		update(st)
		<-obsCtx.Done()
	}

	// Serve CrossSpaceBridgeService on a generation bus and connect a plugin bus
	// with host-stamped plugin ID "glados-core".
	le := logrus.NewEntry(logrus.New())
	childBus, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	bridgeSvc := newCrossSpaceBridgeService(le, nil, src, store, observer)
	addTestController(t, childBus, bridgeSvc)

	pluginBus, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	host := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux(bifrost_rpc.NewInvoker(childBus, bldr_plugin.PluginServerID("glados-core", ""), true)))))
	info := controller.NewInfo("test/plugin-host", controller.MustParseVersion("0.0.1"), "")
	addTestController(t, pluginBus, bifrost_rpc.NewClientController(le, pluginBus, info, host, []string{bldr_plugin.HostServiceIDPrefix}))

	// Open the CrossSpaceBridge Resource client on pluginBus.
	rc, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClientWithServiceID(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux(bifrost_rpc.NewInvoker(childBus, bldr_plugin.PluginServerID("glados-core", ""), true))))),
		s4wave_space_bridge.CrossSpaceBridgeServiceID,
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rc.Release)
	rootRef := rc.AccessRootResource()
	t.Cleanup(rootRef.Release)
	rootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	bridgeClient := s4wave_space_bridge.NewSRPCCrossSpaceBridgeServiceClient(rootClient)

	// Start WatchReach for dst; initial snapshot must report UNBRIDGED with a CLI hint.
	watchCtx, watchCancel := context.WithCancel(ctx)
	t.Cleanup(watchCancel)
	strm, err := bridgeClient.WatchReach(watchCtx, &s4wave_space_bridge.WatchReachRequest{
		Targets: []*device_policy.SpaceAddress{dst},
	})
	if err != nil {
		t.Fatalf("WatchReach: %v", err)
	}
	recvReach := func(want s4wave_space_bridge.CrossSpaceReach) *s4wave_space_bridge.GrantReach {
		t.Helper()
		resp, rerr := strm.Recv()
		if rerr != nil {
			t.Fatalf("WatchReach recv (want %s): %v", want, rerr)
		}
		if len(resp.GetReaches()) != 1 {
			t.Fatalf("WatchReach returned %d reaches, want 1", len(resp.GetReaches()))
		}
		got := resp.GetReaches()[0]
		if got.GetReach() != want {
			t.Fatalf("WatchReach = %s (reason=%q), want %s", got.GetReach(), got.GetReason(), want)
		}
		return got
	}

	initial := recvReach(s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_UNBRIDGED)
	if !strings.Contains(initial.GetCliHint(), "spacewave device bridge grant --preset liaison cjs aperture") {
		t.Fatalf("UNBRIDGED cli_hint = %q, want copy-paste grant command", initial.GetCliHint())
	}
	obsMtx.Lock()
	startsBeforeGrant := observerStarts
	obsMtx.Unlock()
	if startsBeforeGrant != 0 {
		t.Fatalf("WatchReach started %d target observers before any grant existed, want 0", startsBeforeGrant)
	}

	// Write a grant and reload PolicyStore: WatchReach wakes with READY once the
	// grant-retained observer reports target mount+role (skipping any transient
	// TARGET_UNMOUNTED frame before the observer emits).
	grant := &device_policy.CrossSpaceGrant{
		GrantId:   "cjs-to-aperture-glados-core",
		Source:    src,
		PluginId:  "glados-core",
		Target:    dst,
		WorldRead: []*device_policy.WorldReadScope{{TypeId: "glados/goal"}},
	}
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision:        1,
		CrossSpaceGrant: []*device_policy.CrossSpaceGrant{grant},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	var ready *s4wave_space_bridge.GrantReach
	for range 3 {
		resp, rerr := strm.Recv()
		if rerr != nil {
			t.Fatalf("WatchReach recv awaiting READY: %v", rerr)
		}
		if len(resp.GetReaches()) == 1 && resp.GetReaches()[0].GetReach() == s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_READY {
			ready = resp.GetReaches()[0]
			break
		}
	}
	if ready == nil || ready.GetGrantId() != grant.GetGrantId() {
		t.Fatalf("READY reach = %v, want grant %q", ready, grant.GetGrantId())
	}

	// Simulate target unmount, role loss, role restore, and grant revocation.
	setTarget(crossSpaceTargetState{mounted: false, reason: "locked"})
	recvReach(s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_TARGET_UNMOUNTED)

	setTarget(crossSpaceTargetState{mounted: true, roleOK: false, reason: "revoked role"})
	recvReach(s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_TARGET_DENIED)

	setTarget(crossSpaceTargetState{mounted: true, roleOK: true})
	recvReach(s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_READY)

	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{Revision: 2}); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	recvReach(s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_UNBRIDGED)
}

// staticWorldEngineController resolves LookupWorldEngine for one engineID in tests.
type staticWorldEngineController struct {
	engineID string
	engine   world.Engine
}

// GetControllerInfo returns controller metadata.
func (*staticWorldEngineController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/static-world-engine", controller.MustParseVersion("0.0.1"), "test world engine resolver")
}

// Execute blocks until ctx ends.
func (*staticWorldEngineController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// HandleDirective resolves LookupWorldEngine matching engineID.
func (c *staticWorldEngineController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	d, ok := di.GetDirective().(world.LookupWorldEngine)
	if !ok || d.LookupWorldEngineID() != c.engineID {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
		handler.AddValue(c.engine)
		handler.MarkIdle(true)
		<-ctx.Done()
		return nil
	}), nil)
}

// Close releases the test controller.
func (*staticWorldEngineController) Close() error {
	return nil
}

// seedTestSpaceObject writes a typed object into engine for two-Space tests.
func seedTestSpaceObject(ctx context.Context, t *testing.T, engine world.Engine, key, typeID string, body []byte) {
	t.Helper()
	err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create or open the object handle.
		obj, exists, err := ws.GetObject(ctx, key)
		if err != nil {
			world.ReleaseObjectState(obj)
			return err
		}
		if !exists {
			world.ReleaseObjectState(obj)
			obj, err = ws.CreateObject(ctx, key, &bucket.ObjectRef{})
			if err != nil {
				world.ReleaseObjectState(obj)
				return err
			}
		}
		defer world.ReleaseObjectState(obj)

		// Stage and attach the raw body bytes.
		stage, err := ws.StageWorldState(ctx)
		if err != nil {
			return err
		}
		defer stage.Release()
		stageCursor, err := stage.BuildStorageCursor(ctx)
		if err != nil {
			return err
		}
		stagedRef, _, err := stageCursor.PutBlock(ctx, body, nil)
		stageCursor.Release()
		if err != nil {
			return err
		}
		baseRef, _, err := obj.GetRootRef(ctx)
		if err != nil {
			return err
		}
		if _, err := obj.SetRootRef(ctx, &bucket.ObjectRef{RootRef: stagedRef}, world.ObjectRootExpectation(baseRef)); err != nil {
			return err
		}
		if typeID != "" {
			if err := world_types.SetObjectType(ctx, ws, key, typeID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seedTestSpaceObject(%s): %v", key, err)
	}
}

// TestCrossSpaceOpenWorldViewEndToEnd exercises OpenWorldView across two
// Spaces over CrossSpaceBridgeService: reads allowed objects, watches live
// updates, refuses out-of-scope objects and writes with cross-space/unbridged,
// and terminates immediately with cross-space/revoked on policy revoke.
func TestCrossSpaceOpenWorldViewEndToEnd(t *testing.T) {
	// Start a parent bus and a real target Space World Engine for aperture.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	parentBus, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatalf("NewCoreBus: %v", err)
	}
	targetTB, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatalf("world_testbed.Default: %v", err)
	}
	defer targetTB.Release()

	src := &device_policy.SpaceAddress{ProviderId: "local", AccountId: "acc1", SpaceId: "cjs"}
	dst := &device_policy.SpaceAddress{ProviderId: "local", AccountId: "acc1", SpaceId: "aperture"}
	dstRef := sobject.NewSharedObjectRef(dst.GetProviderId(), dst.GetAccountId(), dst.GetSpaceId(), dst.GetSpaceId())
	dstEngineID := space.SpaceEngineId(dstRef)
	addTestController(t, parentBus, &staticWorldEngineController{engineID: dstEngineID, engine: targetTB.Engine})

	// Seed aperture with allowed Goal/Assembly objects and a private Secret object.
	seedTestSpaceObject(ctx, t, targetTB.Engine, "goals/q4", "glados/goal", []byte("ship-cross-space"))
	seedTestSpaceObject(ctx, t, targetTB.Engine, "assembly/core", "glados/assembly", []byte("core-asm"))
	seedTestSpaceObject(ctx, t, targetTB.Engine, "secrets/private", "glados/secret", []byte("do-not-leak"))

	// Configure PolicyStore with a read grant from cjs to aperture.
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision: 1,
		CrossSpaceGrant: []*device_policy.CrossSpaceGrant{{
			GrantId:  "cjs-to-aperture",
			Source:   src,
			PluginId: "glados-core",
			Target:   dst,
			WorldRead: []*device_policy.WorldReadScope{
				{TypeId: "glados/goal"},
				{TypeId: "glados/assembly"},
			},
		}},
	}); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatalf("NewPolicyStore: %v", err)
	}
	observer := func(obsCtx context.Context, _ *device_policy.SpaceAddress, update func(crossSpaceTargetState)) {
		update(crossSpaceTargetState{mounted: true, roleOK: true})
		<-obsCtx.Done()
	}

	// Start crossSpaceBridgeService for cjs on a generation bus and connect via ResourceClient.
	genBus, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatalf("NewCoreBus(gen): %v", err)
	}
	svc := newCrossSpaceBridgeService(le, parentBus, src, store, observer)
	addTestController(t, genBus, svc)

	rc, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClientWithServiceID(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux(
			bifrost_rpc.NewInvoker(genBus, bldr_plugin.PluginServerID("glados-core", ""), true),
		)))),
		s4wave_space_bridge.CrossSpaceBridgeServiceID,
	))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(rc.Release)
	rootRef := rc.AccessRootResource()
	t.Cleanup(rootRef.Release)
	rootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatalf("rootRef.GetClient: %v", err)
	}
	bridgeClient := s4wave_space_bridge.NewSRPCCrossSpaceBridgeServiceClient(rootClient)

	// Wait until WatchReach reports READY for aperture before calling OpenWorldView.
	reachStream, err := bridgeClient.WatchReach(ctx, &s4wave_space_bridge.WatchReachRequest{Targets: []*device_policy.SpaceAddress{dst}})
	if err != nil {
		t.Fatalf("WatchReach: %v", err)
	}
	for {
		resp, err := reachStream.Recv()
		if err != nil {
			t.Fatalf("WatchReach Recv: %v", err)
		}
		if len(resp.GetReaches()) == 1 && resp.GetReaches()[0].GetReach() == s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_READY {
			break
		}
	}

	// Open the read-only scoped World view and wrap it as an SDKEngine.
	openResp, err := bridgeClient.OpenWorldView(ctx, &s4wave_space_bridge.OpenWorldViewRequest{Target: dst})
	if err != nil {
		t.Fatalf("OpenWorldView: %v", err)
	}
	if openResp.GetGrantId() != "cjs-to-aperture" || openResp.GetResourceId() == 0 {
		t.Fatalf("OpenWorldView = %+v, want grant cjs-to-aperture and nonzero resource ID", openResp)
	}
	worldRef := rc.CreateResourceReference(openResp.GetResourceId())
	remoteWorld, err := sdk_world_engine.NewSDKEngine(rc, worldRef)
	if err != nil {
		worldRef.Release()
		t.Fatalf("NewSDKEngine: %v", err)
	}
	defer remoteWorld.Release()

	// Verify allowed batch reads and out-of-scope refusal through the live Resource boundary.
	rtx, err := remoteWorld.NewTransaction(ctx, false)
	if err != nil {
		t.Fatalf("remoteWorld.NewTransaction(read): %v", err)
	}
	bodies, _, _, err := rtx.GetObjectBodiesBatchPage(ctx, []string{"goals/q4", "assembly/core"}, 1<<20)
	if err != nil || len(bodies) != 2 || string(bodies[0].Body) != "ship-cross-space" || string(bodies[1].Body) != "core-asm" {
		rtx.Discard()
		t.Fatalf("GetObjectBodiesBatchPage = (%v, %v), want allowed objects", bodies, err)
	}
	obj, _, err := rtx.GetObject(ctx, "secrets/private")
	world.ReleaseObjectState(obj)
	if s4wave_space_bridge.ErrorCode(err) != s4wave_space_bridge.ErrCodeUnbridged {
		rtx.Discard()
		t.Fatalf("GetObject(secrets/private) err = %v, want cross-space/unbridged", err)
	}
	rtx.Discard()
	if _, err := remoteWorld.NewTransaction(ctx, true); s4wave_space_bridge.ErrorCode(err) != s4wave_space_bridge.ErrCodeUnbridged {
		t.Fatalf("NewTransaction(write) err = %v, want cross-space/unbridged", err)
	}

	// Start a live WatchChanges stream, receive an update, then revoke the grant.
	startSeq, err := targetTB.Engine.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno: %v", err)
	}
	watchEvents := make(chan *world.ChangeSet, 4)
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- remoteWorld.WatchChanges(ctx, startSeq, nil, func(_ uint64, cs *world.ChangeSet) error {
			watchEvents <- cs
			return nil
		})
	}()
	time.Sleep(40 * time.Millisecond)

	// Push an update to goals/q4 in aperture and confirm cjs observes it live.
	seedTestSpaceObject(ctx, t, targetTB.Engine, "goals/q4", "", []byte("ship-cross-space-v2"))
	select {
	case ev := <-watchEvents:
		if !slices.Contains(ev.Keys, "goals/q4") {
			t.Fatalf("watch event keys = %v, want goals/q4", ev.Keys)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cross-Space live update")
	}

	// Revoke the grant in PolicyStore and confirm immediate termination.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{Revision: 2}); err != nil {
		t.Fatalf("WriteFile revoke: %v", err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload revoke: %v", err)
	}
	select {
	case err := <-watchDone:
		if err == nil {
			t.Fatal("WatchChanges returned nil after grant revocation, want error")
		}
		if code := s4wave_space_bridge.ErrorCode(err); code != "" && code != s4wave_space_bridge.ErrCodeRevoked {
			t.Fatalf("WatchChanges error code = %q (%v), want %q", code, err, s4wave_space_bridge.ErrCodeRevoked)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WatchChanges cancellation after revoke")
	}

	// Confirm subsequent RPCs on the revoked view fail.
	if _, err := remoteWorld.GetSeqno(ctx); err == nil {
		t.Fatal("remoteWorld.GetSeqno succeeded after grant revocation, want error")
	}
}

// staticRunningPlugin satisfies bldr_plugin.RunningPlugin for OpenService tests.
type staticRunningPlugin struct {
	client srpc.Client
}

// GetRpcClient returns the test plugin's SRPC client.
func (p *staticRunningPlugin) GetRpcClient() srpc.Client {
	return p.client
}

// staticPluginLoaderController resolves LoadPlugin directives for one
// (pluginID, instanceKey) pair in OpenService tests.
type staticPluginLoaderController struct {
	pluginID    string
	instanceKey string
	running     bldr_plugin.RunningPlugin
}

// GetControllerInfo returns controller metadata.
func (*staticPluginLoaderController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/static-plugin-loader", controller.MustParseVersion("0.0.1"), "test plugin loader")
}

// Execute blocks until ctx ends.
func (*staticPluginLoaderController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// HandleDirective resolves LoadPlugin matching pluginID and instanceKey.
func (c *staticPluginLoaderController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	d, ok := di.GetDirective().(bldr_plugin.LoadPlugin)
	if !ok || d.LoadPluginID() != c.pluginID || d.LoadPluginInstanceKey() != c.instanceKey {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, handler directive.ResolverHandler) error {
		handler.AddValue(c.running)
		handler.MarkIdle(true)
		<-ctx.Done()
		return nil
	}), nil)
}

// Close releases the test controller.
func (*staticPluginLoaderController) Close() error {
	return nil
}

// TestCrossSpaceOpenServiceEndToEnd verifies CrossSpaceBridge.OpenService
// forwards only the granted service_id with host-stamped PluginCaller grant
// metadata and ScopeParams, refuses ungranted services on the same stream, and
// cancels in-flight RPCs immediately when PolicyStore revokes the grant.
func TestCrossSpaceOpenServiceEndToEnd(t *testing.T) {
	// Set up parent bus and register a fake target plugin for aperture.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	parentBus, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatalf("NewCoreBus: %v", err)
	}

	src := &device_policy.SpaceAddress{ProviderId: "local", AccountId: "acc1", SpaceId: "cjs"}
	dst := &device_policy.SpaceAddress{ProviderId: "local", AccountId: "acc1", SpaceId: "aperture"}
	dstRef := sobject.NewSharedObjectRef(dst.GetProviderId(), dst.GetAccountId(), dst.GetSpaceId(), dst.GetSpaceId())
	dstEngineID := space.SpaceEngineId(dstRef)

	// Build a target Plugin server serving one granted service and one forbidden service.
	var capturedCaller *bldr_plugin.PluginCaller
	var forbiddenCalled bool
	blockStarted := make(chan struct{}, 1)
	blockCanceled := make(chan struct{}, 1)
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, &testPluginRpcServer{
		serve: func(strm bldr_plugin.SRPCPlugin_PluginRpcStream) error {
			return bldr_plugin.ServePluginRpc(strm, func(_ *bldr_plugin.PluginCaller) srpc.Invoker {
				return srpc.InvokerFunc(func(serviceID, methodID string, call srpc.Stream) (bool, error) {
					switch serviceID {
					case "glados.provider.RemoteProviderProxy":
						capturedCaller = bldr_plugin.PluginCallerFromContext(call.Context())
						if methodID == "Block" {
							blockStarted <- struct{}{}
							<-call.Context().Done()
							blockCanceled <- struct{}{}
							return true, call.Context().Err()
						}
						return true, call.MsgSend(&s4wave_space_bridge.OpenWorldViewResponse{GrantId: "ok"})
					case "glados.secret.Forbidden":
						forbiddenCalled = true
						return true, nil
					default:
						return false, nil
					}
				})
			})
		},
	}); err != nil {
		t.Fatalf("SRPCRegisterPlugin: %v", err)
	}
	targetClient := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux)))
	addTestController(t, parentBus, &staticPluginLoaderController{
		pluginID:    "glados-core",
		instanceKey: dstEngineID,
		running:     &staticRunningPlugin{client: targetClient},
	})

	// Configure PolicyStore granting cjs/glados-core access to RemoteProviderProxy with provider param.
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		Revision: 1,
		CrossSpaceGrant: []*device_policy.CrossSpaceGrant{{
			GrantId:  "cjs-to-aperture-llm",
			Source:   src,
			PluginId: "glados-core",
			Target:   dst,
			ServiceCall: []*device_policy.ServiceCallScope{{
				PluginId:  "glados-core",
				ServiceId: "glados.provider.RemoteProviderProxy",
				Params:    []*device_policy.ScopeParam{{Key: "provider", Value: "claude-code/default"}},
			}},
		}},
	}); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatalf("NewPolicyStore: %v", err)
	}
	observer := func(obsCtx context.Context, _ *device_policy.SpaceAddress, update func(crossSpaceTargetState)) {
		update(crossSpaceTargetState{mounted: true, roleOK: true})
		<-obsCtx.Done()
	}

	// Start crossSpaceBridgeService for cjs and wait for READY reach.
	genBus, _, err := controllerbus_core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatalf("NewCoreBus(gen): %v", err)
	}
	addTestController(t, genBus, newCrossSpaceBridgeService(le, parentBus, src, store, observer))
	rc, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClientWithServiceID(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srpc.NewMux(
			bifrost_rpc.NewInvoker(genBus, bldr_plugin.PluginServerID("glados-core", ""), true),
		)))),
		s4wave_space_bridge.CrossSpaceBridgeServiceID,
	))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(rc.Release)
	rootRef := rc.AccessRootResource()
	t.Cleanup(rootRef.Release)
	rootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatalf("rootRef.GetClient: %v", err)
	}
	bridgeClient := s4wave_space_bridge.NewSRPCCrossSpaceBridgeServiceClient(rootClient)
	reachStream, err := bridgeClient.WatchReach(ctx, &s4wave_space_bridge.WatchReachRequest{Targets: []*device_policy.SpaceAddress{dst}})
	if err != nil {
		t.Fatalf("WatchReach: %v", err)
	}
	for {
		resp, err := reachStream.Recv()
		if err != nil {
			t.Fatalf("WatchReach Recv: %v", err)
		}
		if len(resp.GetReaches()) == 1 && resp.GetReaches()[0].GetReach() == s4wave_space_bridge.CrossSpaceReach_CROSS_SPACE_REACH_READY {
			break
		}
	}

	// Open an OpenService client targeting glados.provider.RemoteProviderProxy.
	svcTarget := &s4wave_space_bridge.OpenServiceTarget{
		Target:    dst,
		PluginId:  "glados-core",
		ServiceId: "glados.provider.RemoteProviderProxy",
	}
	svcClient := rpcstream.NewRpcStreamClient(bridgeClient.OpenService, svcTarget.ComponentID(), true)

	// Verify an allowed call succeeds and stamps PluginCaller grant metadata and params.
	out := &s4wave_space_bridge.OpenWorldViewResponse{}
	if err := svcClient.ExecCall(ctx, "glados.provider.RemoteProviderProxy", "Ping", &s4wave_space_bridge.OpenWorldViewRequest{}, out); err != nil {
		t.Fatalf("OpenService allowed call: %v", err)
	}
	if out.GetGrantId() != "ok" || capturedCaller == nil {
		t.Fatalf("unexpected call outcome: out=%+v caller=%+v", out, capturedCaller)
	}
	if capturedCaller.GetPluginId() != "glados-core" ||
		capturedCaller.GetCrossSpaceGrantId() != "cjs-to-aperture-llm" ||
		capturedCaller.GetCrossSpaceSourceSpaceId() != "cjs" ||
		!slices.Equal(bldr_plugin.PluginCallerParamValues(capturedCaller, "provider"), []string{"claude-code/default"}) {
		t.Fatalf("unexpected stamped PluginCaller: %+v", capturedCaller)
	}

	// Verify calling a different service_id on the same stream is refused without reaching the target.
	err = svcClient.ExecCall(ctx, "glados.secret.Forbidden", "Read", &s4wave_space_bridge.OpenWorldViewRequest{}, &s4wave_space_bridge.OpenWorldViewResponse{})
	if s4wave_space_bridge.ErrorCode(err) != s4wave_space_bridge.ErrCodeUnbridged || forbiddenCalled {
		t.Fatalf("forbidden service call = (%v, called=%v), want cross-space/unbridged and called=false", err, forbiddenCalled)
	}

	// Start an in-flight blocking RPC and confirm grant revocation cancels it immediately.
	callDone := make(chan error, 1)
	go func() {
		callDone <- svcClient.ExecCall(ctx, "glados.provider.RemoteProviderProxy", "Block", &s4wave_space_bridge.OpenWorldViewRequest{}, &s4wave_space_bridge.OpenWorldViewResponse{})
	}()
	select {
	case <-blockStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocking RPC to reach target plugin")
	}
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{Revision: 2}); err != nil {
		t.Fatalf("WriteFile revoke: %v", err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload revoke: %v", err)
	}
	select {
	case <-blockCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for target plugin RPC context cancellation on grant revoke")
	}
	select {
	case err := <-callDone:
		if err == nil {
			t.Fatal("blocking RPC returned nil after grant revoke, want error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for client ExecCall to fail on grant revoke")
	}
}

// testPluginRpcServer adapts a function to bldr_plugin.SRPCPluginServer.
type testPluginRpcServer struct {
	serve func(bldr_plugin.SRPCPlugin_PluginRpcStream) error
}

// PluginRpc delegates to serve.
func (s *testPluginRpcServer) PluginRpc(strm bldr_plugin.SRPCPlugin_PluginRpcStream) error {
	return s.serve(strm)
}
