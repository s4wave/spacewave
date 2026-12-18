package resource_root_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_root "github.com/s4wave/spacewave/core/resource/root"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/core/sobject"
	space "github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	s4wave_cdn "github.com/s4wave/spacewave/sdk/cdn"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_sobject "github.com/s4wave/spacewave/sdk/sobject"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// TestPluginCallerPinningAndSessionGateway exercises the full CoreRootServer +
// SessionResource + SharedObjectResource stack behind NewPluginCallerFilter
// with two local accounts and two Spaces in account 1. It proves that:
//   - a non-host plugin bound to Space A sees only account 1 in ListSessions
//     and WatchSessions, cannot mount account 2, sees only Space A in
//     WatchResourcesList, cannot mount or watch health of Space B, can mount
//     Space A and its body, and is refused unlisted governance methods;
//   - a plugin granted LaunchApproval.session_gateway_plugin_ids (glados-matrix)
//     retains multi-account and multi-Space gateway access.
func TestPluginCallerPinningAndSessionGateway(t *testing.T) {
	// Set up a testbed with a local provider, Session controller, and Space body factory.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world.NewEngineFactory(tb.Bus, space_world.OpTypes{}))

	_, sessCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&session_controller.Config{
		VolumeId: tb.EngineVolumeID,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessCtrlRef.Release)

	const providerID = "local"
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: providerID,
		PeerId:     tb.Volume.GetPeerID().String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provCtrlRef.Release)

	_, spaceCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(spaceCtrlRef.Release)

	provVal, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, providerID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	localProv := provVal.(*provider_local.Provider)

	sessCtrl, sessCtrlLookupRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessCtrlLookupRef.Release)

	// Create two local accounts and register both Sessions.
	createSession := func() (*session.SessionRef, uint32) {
		t.Helper()
		sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		entry, err := sessCtrl.RegisterSession(ctx, sessRef, &session.SessionMetadata{
			ProviderDisplayName: "Local",
			ProviderId:          providerID,
			ProviderAccountId:   sessRef.GetProviderResourceRef().GetProviderAccountId(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return sessRef, entry.GetSessionIndex()
	}
	sess1Ref, sess1Idx := createSession()
	sess2Ref, sess2Idx := createSession()
	acct1ID := sess1Ref.GetProviderResourceRef().GetProviderAccountId()

	// Create Space A and Space B inside account 1.
	createSpace := func(accountID, id, name string) string {
		t.Helper()
		accVal, accRef, err := provider.ExAccessProviderAccount(ctx, tb.Bus, providerID, accountID, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer accRef.Release()
		soProv, err := sobject.GetSharedObjectProviderAccountFeature(ctx, accVal)
		if err != nil {
			t.Fatal(err)
		}
		meta, err := space.NewSharedObjectMeta(name)
		if err != nil {
			t.Fatal(err)
		}
		created, err := soProv.CreateSharedObject(ctx, id, meta, "", "")
		if err != nil {
			t.Fatal(err)
		}
		return created.GetProviderResourceRef().GetId()
	}
	spaceAID := createSpace(acct1ID, "01j0000000000000000000000a", "Space A")
	spaceBID := createSpace(acct1ID, "01j0000000000000000000000b", "Space B")

	// Write a Device policy granting glados-matrix session-gateway approval in Space A.
	stateRoot := t.TempDir()
	policy := &device_policy.DevicePolicy{
		LaunchApproval: []*device_policy.LaunchApproval{
			{SpaceId: spaceAID, SessionGatewayPluginIds: []string{"glados-matrix"}},
		},
	}
	if err := device_policy.WriteFile(stateRoot, policy); err != nil {
		t.Fatal(err)
	}
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}

	// Serve a real CoreRootServer behind NewPluginCallerFilter through stamped PluginRpc.
	le := logrus.NewEntry(logrus.New())
	rootSrv := resource_root.NewCoreRootServer(le, tb.Bus, nil, nil)
	t.Cleanup(rootSrv.Close)

	rootMux := srpc.NewMux()
	if err := rootSrv.Register(rootMux); err != nil {
		t.Fatal(err)
	}
	coreMux := srpc.NewMux()
	server := resource_server.NewFilteredResourceServer(rootMux, resource_root.NewPluginCallerFilter(le, store), "")
	if err := server.Register(coreMux); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, stampedPlugin{inv: coreMux}); err != nil {
		t.Fatal(err)
	}
	pluginClient := bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))

	openRootAs := func(caller *bldr_plugin.PluginCaller) (*resource_client.Client, s4wave_root.SRPCRootResourceServiceClient) {
		t.Helper()
		conn := rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, caller.ComponentID(), true)
		rc, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(conn))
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
		return rc, s4wave_root.NewSRPCRootResourceServiceClient(rootClient)
	}

	// Exercise an ordinary non-host plugin bound to Space A in account 1.
	spaceABinding := space.SpaceEngineId(sobject.NewSharedObjectRef(providerID, acct1ID, spaceAID, spaceAID))
	pinnedRC, pinnedRoot := openRootAs(&bldr_plugin.PluginCaller{PluginId: "glados-core", BindingKey: spaceABinding})

	// ListSessions and WatchSessions return only account 1.
	listed, err := pinnedRoot.ListSessions(ctx, &s4wave_root.ListSessionsRequest{})
	if err != nil {
		t.Fatalf("pinned ListSessions: %v", err)
	}
	if len(listed.GetSessions()) != 1 || listed.GetSessions()[0].GetSessionIndex() != sess1Idx {
		t.Fatalf("pinned ListSessions returned %d entries, want only session %d", len(listed.GetSessions()), sess1Idx)
	}
	watchCtx, watchCancel := context.WithCancel(ctx)
	watchSessStrm, err := pinnedRoot.WatchSessions(watchCtx, &s4wave_root.WatchSessionsRequest{})
	if err != nil {
		t.Fatalf("pinned WatchSessions: %v", err)
	}
	firstSessions, err := watchSessStrm.Recv()
	watchCancel()
	if err != nil {
		t.Fatalf("pinned WatchSessions recv: %v", err)
	}
	if len(firstSessions.GetSessions()) != 1 || firstSessions.GetSessions()[0].GetSessionIndex() != sess1Idx {
		t.Fatalf("pinned WatchSessions returned %d entries, want only session %d", len(firstSessions.GetSessions()), sess1Idx)
	}

	// Mounting account 2 or a missing index is uniformly refused (no index probing).
	_, err = pinnedRoot.MountSession(ctx, &s4wave_root.MountSessionRequest{SessionRef: sess2Ref})
	requireRefused(t, "pinned MountSession account 2", err)
	_, err = pinnedRoot.MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: sess2Idx})
	requireRefused(t, "pinned MountSessionByIdx account 2", err)
	_, err = pinnedRoot.MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: 999})
	requireRefused(t, "pinned MountSessionByIdx missing index", err)

	// CDN GetCdnSpaceId is allowed, while CopyV86ImageToSpace (cross-Space write) is refused.
	cdnResp, err := pinnedRoot.GetCdn(ctx, &s4wave_root.GetCdnRequest{})
	if err != nil || cdnResp.GetResourceId() == 0 {
		t.Fatalf("pinned GetCdn = (%v, %v), want valid ResourceId", cdnResp, err)
	}
	cdnRef := pinnedRC.CreateResourceReference(cdnResp.GetResourceId())
	t.Cleanup(cdnRef.Release)
	cdnClient, err := cdnRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	cdnSvc := s4wave_cdn.NewSRPCCdnResourceServiceClient(cdnClient)
	if _, err := cdnSvc.GetCdnSpaceId(ctx, &s4wave_cdn.GetCdnSpaceIdRequest{}); err != nil {
		t.Fatalf("pinned GetCdnSpaceId: %v", err)
	}
	copyStrm, err := cdnSvc.CopyV86ImageToSpace(ctx, &s4wave_cdn.CopyV86ImageToSpaceRequest{SessionIdx: sess2Idx, DstSpaceId: spaceBID})
	if err == nil {
		_, err = copyStrm.Recv()
	}
	requireRefused(t, "pinned CopyV86ImageToSpace", err)

	// Empty and non-Space binding keys see no sessions and cannot mount any session.
	for _, badBinding := range []string{"", "not-a-space"} {
		_, badRoot := openRootAs(&bldr_plugin.PluginCaller{PluginId: "unbound", BindingKey: badBinding})
		badListed, err := badRoot.ListSessions(ctx, &s4wave_root.ListSessionsRequest{})
		if err != nil {
			t.Fatalf("bad binding %q ListSessions: %v", badBinding, err)
		}
		if len(badListed.GetSessions()) != 0 {
			t.Fatalf("bad binding %q ListSessions returned %d entries, want 0", badBinding, len(badListed.GetSessions()))
		}
		_, err = badRoot.MountSession(ctx, &s4wave_root.MountSessionRequest{SessionRef: sess1Ref})
		requireRefused(t, "bad binding MountSession", err)
		_, err = badRoot.MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: sess1Idx})
		requireRefused(t, "bad binding MountSessionByIdx", err)
	}

	// Unlisted root governance methods are refused by the allow list.
	_, err = pinnedRoot.LookupProvider(ctx, &s4wave_root.LookupProviderRequest{ProviderId: providerID})
	requireRefused(t, "pinned LookupProvider", err)
	_, err = pinnedRoot.GetDebugDb(ctx, &s4wave_root.GetDebugDbRequest{})
	requireRefused(t, "pinned GetDebugDb", err)
	_, err = pinnedRoot.MountApp(ctx, &s4wave_root.MountAppRequest{})
	requireRefused(t, "pinned MountApp", err)
	_, err = pinnedRoot.AccessStateAtom(ctx, &s4wave_root.AccessStateAtomRequest{})
	requireRefused(t, "pinned AccessStateAtom", err)

	// Mounting account 1 succeeds; WatchResourcesList returns only Space A.
	mounted1, err := pinnedRoot.MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: sess1Idx})
	if err != nil {
		t.Fatalf("pinned MountSessionByIdx account 1: %v", err)
	}
	sess1ResRef := pinnedRC.CreateResourceReference(mounted1.GetResourceId())
	t.Cleanup(sess1ResRef.Release)
	sess1Client, err := sess1ResRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	pinnedSess := s4wave_session.NewSRPCSessionResourceServiceClient(sess1Client)

	resListCtx, resListCancel := context.WithCancel(ctx)
	resListStrm, err := pinnedSess.WatchResourcesList(resListCtx, &s4wave_session.WatchResourcesListRequest{})
	if err != nil {
		t.Fatalf("pinned WatchResourcesList: %v", err)
	}
	resListResp, err := resListStrm.Recv()
	resListCancel()
	if err != nil {
		t.Fatalf("pinned WatchResourcesList recv: %v", err)
	}
	if len(resListResp.GetSpacesList()) != 1 || resListResp.GetSpacesList()[0].GetEntry().GetRef().GetProviderResourceRef().GetId() != spaceAID {
		t.Fatalf("pinned WatchResourcesList returned %d spaces, want only %s", len(resListResp.GetSpacesList()), spaceAID)
	}

	// Unlisted Session governance methods are refused.
	_, err = pinnedSess.CreateSpace(ctx, &s4wave_session.CreateSpaceRequest{SpaceName: "Unauthorized"})
	requireRefused(t, "pinned CreateSpace", err)
	_, err = pinnedSess.RenameSpace(ctx, &s4wave_session.RenameSpaceRequest{SharedObjectId: spaceAID})
	requireRefused(t, "pinned RenameSpace", err)
	_, err = pinnedSess.EnsureDeveloperSpace(ctx, &s4wave_session.EnsureDeveloperSpaceRequest{})
	requireRefused(t, "pinned EnsureDeveloperSpace", err)
	_, err = pinnedSess.AccessPeerTransport(ctx, &s4wave_session.AccessPeerTransportRequest{ServeResources: true})
	requireRefused(t, "pinned AccessPeerTransport serve_resources", err)
	_, err = pinnedSess.AccessPeerTransport(ctx, &s4wave_session.AccessPeerTransportRequest{UdpListenAddr: "127.0.0.1:0"})
	requireRefused(t, "pinned AccessPeerTransport udp_listen_addr", err)
	_, err = pinnedSess.ListSpaceParticipants(ctx, &s4wave_session.ListSpaceParticipantsRequest{})
	requireRefused(t, "pinned ListSpaceParticipants", err)
	_, err = pinnedSess.AccessStateAtom(ctx, &s4wave_session.AccessSessionStateAtomRequest{})
	requireRefused(t, "pinned Session AccessStateAtom", err)

	// Process-wide SystemStatusService on the mounted Session is refused to non-host plugins.
	statusStrm, err := s4wave_status.NewSRPCSystemStatusServiceClient(sess1Client).WatchPlugins(ctx, &s4wave_status.WatchPluginsRequest{})
	if err == nil {
		_, err = statusStrm.Recv()
	}
	requireRefused(t, "pinned SystemStatusService.WatchPlugins", err)

	// Mounting or watching health of Space B is refused with an RPC error.
	if _, err := pinnedSess.MountSharedObject(ctx, &s4wave_session.MountSharedObjectRequest{SharedObjectId: spaceBID}); err == nil || !strings.Contains(err.Error(), "not bound to Space") {
		t.Fatalf("pinned MountSharedObject Space B = %v, want not bound to Space error", err)
	}
	healthStrm, err := pinnedSess.WatchSharedObjectHealth(ctx, &s4wave_session.WatchSharedObjectHealthRequest{SharedObjectId: spaceBID})
	if err == nil {
		_, err = healthStrm.Recv()
	}
	if err == nil || !strings.Contains(err.Error(), "not bound to Space") {
		t.Fatalf("pinned WatchSharedObjectHealth Space B = %v, want not bound to Space error", err)
	}

	// Mounting Space A and its Space body succeeds for the pinned plugin.
	mountedSpaceA, err := pinnedSess.MountSharedObject(ctx, &s4wave_session.MountSharedObjectRequest{SharedObjectId: spaceAID})
	if err != nil || mountedSpaceA.GetResourceId() == 0 {
		t.Fatalf("pinned MountSharedObject Space A = (%v, %v), want valid ResourceId", mountedSpaceA, err)
	}
	soARef := pinnedRC.CreateResourceReference(mountedSpaceA.GetResourceId())
	t.Cleanup(soARef.Release)
	soAClient, err := soARef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	bodyResp, err := s4wave_sobject.NewSRPCSharedObjectResourceServiceClient(soAClient).MountSharedObjectBody(ctx, &s4wave_sobject.MountSharedObjectBodyRequest{})
	if err != nil || bodyResp.GetResourceId() == 0 {
		t.Fatalf("pinned MountSharedObjectBody Space A = (%v, %v), want valid ResourceId", bodyResp, err)
	}
	bodyRef := pinnedRC.CreateResourceReference(bodyResp.GetResourceId())
	t.Cleanup(bodyRef.Release)

	// Exercise a session-gateway approved plugin (glados-matrix) bound to Space A.
	gwRC, gwRoot := openRootAs(&bldr_plugin.PluginCaller{PluginId: "glados-matrix", BindingKey: spaceABinding})

	gwListed, err := gwRoot.ListSessions(ctx, &s4wave_root.ListSessionsRequest{})
	if err != nil {
		t.Fatalf("gateway ListSessions: %v", err)
	}
	if len(gwListed.GetSessions()) != 2 {
		t.Fatalf("gateway ListSessions returned %d entries, want 2", len(gwListed.GetSessions()))
	}
	gwProv, err := gwRoot.LookupProvider(ctx, &s4wave_root.LookupProviderRequest{ProviderId: providerID})
	if err != nil || gwProv.GetResourceId() == 0 {
		t.Fatalf("gateway LookupProvider = (%v, %v), want valid ResourceId", gwProv, err)
	}
	gwProvRef := gwRC.CreateResourceReference(gwProv.GetResourceId())
	t.Cleanup(gwProvRef.Release)

	// Gateway can mount account 2 and mount Space B under account 1.
	gwMount2, err := gwRoot.MountSession(ctx, &s4wave_root.MountSessionRequest{SessionRef: sess2Ref})
	if err != nil || gwMount2.GetResourceId() == 0 {
		t.Fatalf("gateway MountSession account 2 = (%v, %v), want valid ResourceId", gwMount2, err)
	}
	gwSess2Ref := gwRC.CreateResourceReference(gwMount2.GetResourceId())
	t.Cleanup(gwSess2Ref.Release)

	gwMount1, err := gwRoot.MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: sess1Idx})
	if err != nil {
		t.Fatalf("gateway MountSessionByIdx account 1: %v", err)
	}
	gwSess1Ref := gwRC.CreateResourceReference(gwMount1.GetResourceId())
	t.Cleanup(gwSess1Ref.Release)
	gwSess1Client, err := gwSess1Ref.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	gwSess1 := s4wave_session.NewSRPCSessionResourceServiceClient(gwSess1Client)

	gwListCtx, gwListCancel := context.WithCancel(ctx)
	gwListStrm, err := gwSess1.WatchResourcesList(gwListCtx, &s4wave_session.WatchResourcesListRequest{})
	if err != nil {
		t.Fatalf("gateway WatchResourcesList: %v", err)
	}
	gwListResp, err := gwListStrm.Recv()
	gwListCancel()
	if err != nil {
		t.Fatalf("gateway WatchResourcesList recv: %v", err)
	}
	if len(gwListResp.GetSpacesList()) != 2 {
		t.Fatalf("gateway WatchResourcesList returned %d spaces, want 2", len(gwListResp.GetSpacesList()))
	}
	gwMountB, err := gwSess1.MountSharedObject(ctx, &s4wave_session.MountSharedObjectRequest{SharedObjectId: spaceBID})
	if err != nil || gwMountB.GetResourceId() == 0 {
		t.Fatalf("gateway MountSharedObject Space B = (%v, %v), want valid ResourceId", gwMountB, err)
	}
	gwSoBRef := gwRC.CreateResourceReference(gwMountB.GetResourceId())
	t.Cleanup(gwSoBRef.Release)

	// Register a 3rd account while WatchSessions is open; the gateway sees it while the pinned caller does not.
	livePinCtx, livePinCancel := context.WithCancel(ctx)
	defer livePinCancel()
	livePinStrm, err := pinnedRoot.WatchSessions(livePinCtx, &s4wave_root.WatchSessionsRequest{})
	if err != nil {
		t.Fatalf("live pinned WatchSessions: %v", err)
	}
	if initPin, err := livePinStrm.Recv(); err != nil || len(initPin.GetSessions()) != 1 {
		t.Fatalf("live pinned WatchSessions initial = (%v, %v), want 1 session", initPin, err)
	}
	liveGwCtx, liveGwCancel := context.WithCancel(ctx)
	defer liveGwCancel()
	liveGwStrm, err := gwRoot.WatchSessions(liveGwCtx, &s4wave_root.WatchSessionsRequest{})
	if err != nil {
		t.Fatalf("live gateway WatchSessions: %v", err)
	}
	if initGw, err := liveGwStrm.Recv(); err != nil || len(initGw.GetSessions()) != 2 {
		t.Fatalf("live gateway WatchSessions initial = (%v, %v), want 2 sessions", initGw, err)
	}
	_, _ = createSession()
	if updatedGw, err := liveGwStrm.Recv(); err != nil || len(updatedGw.GetSessions()) != 3 {
		t.Fatalf("live gateway WatchSessions after 3rd session = (%v, %v), want 3 sessions", updatedGw, err)
	}
	pinUpdateCh := make(chan *s4wave_root.WatchSessionsResponse, 1)
	go func() {
		if resp, err := livePinStrm.Recv(); err == nil {
			pinUpdateCh <- resp
		}
	}()
	select {
	case unexpected := <-pinUpdateCh:
		t.Fatalf("live pinned WatchSessions leaked foreign session update: %v", unexpected.GetSessions())
	case <-time.After(150 * time.Millisecond):
	}
}
