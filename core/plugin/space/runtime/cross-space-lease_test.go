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
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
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
