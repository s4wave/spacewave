package proxy

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	s4wave_provider "github.com/s4wave/spacewave/core/provider"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	core_session "github.com/s4wave/spacewave/core/session"
	core_sobject "github.com/s4wave/spacewave/core/sobject"
	core_space "github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_sobject "github.com/s4wave/spacewave/sdk/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

func TestParseRuntimeTargetRejectsSSHOptionInjection(t *testing.T) {
	badTargets := []string{
		"ssh://-oProxyCommand=evil@host/sock",
		"ssh://-evilhost/sock",
		"ssh://user@-evilhost/sock",
	}
	for _, raw := range badTargets {
		if _, err := ParseRuntimeTarget(raw); err == nil {
			t.Fatalf("ParseRuntimeTarget(%q) succeeded, want error", raw)
		}
	}
	if _, err := dialSSHUnixSocket(t.Context(), "-oProxyCommand=evil", "/tmp/s.sock"); err == nil {
		t.Fatal("dialSSHUnixSocket accepted leading-dash host")
	}
	if _, err := dialSSHUnixSocket(t.Context(), "host", "-oProxyCommand=evil"); err == nil {
		t.Fatal("dialSSHUnixSocket accepted leading-dash socket path")
	}
}

func TestBlockCacheCompactsOrderOnEviction(t *testing.T) {
	cache := NewBlockCache(128)
	payload := make([]byte, 32)
	for i := range 1000 {
		cache.PutOwned("k-"+strconv.Itoa(i), payload)
	}
	cache.mtx.RLock()
	orderLen := len(cache.order)
	orderCap := cap(cache.order)
	cache.mtx.RUnlock()
	if orderLen > 256 || orderCap > 512 {
		t.Fatalf("BlockCache order leaked memory across evictions: len=%d cap=%d", orderLen, orderCap)
	}
}

func TestPluginAssetsControllerExecuteAndReadCtxNoRace(t *testing.T) {
	ctrl, err := NewPluginAssetsController(nil, "unix:///tmp/nonexistent-p6.sock", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- ctrl.Execute(ctx)
	}()
	// Trigger openPluginUnixFS concurrently while Execute stores c.ctx.
	callCtx, callCancel := context.WithCancel(t.Context())
	callCancel()
	_, _, _ = ctrl.openPluginUnixFS(callCtx, "plugin-assets/test", "plugin-assets/", "root", nil)
	cancel()
	<-done
}

type twoSpaceBarrier struct {
	mtx     sync.Mutex
	arrived int
	target  int
	done    chan struct{}
}

func newTwoSpaceBarrier(target int) *twoSpaceBarrier {
	return &twoSpaceBarrier{target: target, done: make(chan struct{})}
}

func (b *twoSpaceBarrier) wait(ctx context.Context) {
	b.mtx.Lock()
	b.arrived++
	if b.arrived == b.target {
		close(b.done)
	}
	ch := b.done
	b.mtx.Unlock()
	select {
	case <-ch:
	case <-ctx.Done():
	}
}

type mockAssetsRootServer struct {
	s4wave_root.SRPCRootResourceServiceServer
	sessionMux srpc.Invoker
}

func (s *mockAssetsRootServer) ListSessions(_ context.Context, _ *s4wave_root.ListSessionsRequest) (*s4wave_root.ListSessionsResponse, error) {
	return &s4wave_root.ListSessionsResponse{
		Sessions: []*core_session.SessionListEntry{
			{SessionIndex: 0, SessionRef: &core_session.SessionRef{}},
		},
	}, nil
}

func (s *mockAssetsRootServer) MountSession(ctx context.Context, _ *s4wave_root.MountSessionRequest) (*s4wave_root.MountSessionResponse, error) {
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	id, err := client.AddResource(s.sessionMux, nil)
	if err != nil {
		return nil, err
	}
	return &s4wave_root.MountSessionResponse{ResourceId: id}, nil
}

type mockAssetsSessionServer struct {
	s4wave_session.SRPCSessionResourceServiceServer
	spaces []string
	soMux  srpc.Invoker
}

func (s *mockAssetsSessionServer) WatchResourcesList(
	_ *s4wave_session.WatchResourcesListRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchResourcesListStream,
) error {
	entries := make([]*core_space.SpaceSoListEntry, len(s.spaces))
	for i, id := range s.spaces {
		entries[i] = &core_space.SpaceSoListEntry{
			Entry: &core_sobject.SharedObjectListEntry{
				Ref: &core_sobject.SharedObjectRef{
					ProviderResourceRef: &s4wave_provider.ProviderResourceRef{Id: id},
				},
			},
		}
	}
	if err := strm.Send(&s4wave_session.WatchResourcesListResponse{SpacesList: entries}); err != nil {
		return err
	}
	<-strm.Context().Done()
	return strm.Context().Err()
}

func (s *mockAssetsSessionServer) MountSharedObject(ctx context.Context, _ *s4wave_session.MountSharedObjectRequest) (*s4wave_session.MountSharedObjectResponse, error) {
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	id, err := client.AddResource(s.soMux, nil)
	if err != nil {
		return nil, err
	}
	return &s4wave_session.MountSharedObjectResponse{ResourceId: id}, nil
}

type mockAssetsSOServer struct {
	s4wave_sobject.SRPCSharedObjectResourceServiceServer
	spaceMux srpc.Invoker
}

func (s *mockAssetsSOServer) MountSharedObjectBody(ctx context.Context, _ *s4wave_sobject.MountSharedObjectBodyRequest) (*s4wave_sobject.MountSharedObjectBodyResponse, error) {
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	id, err := client.AddResource(s.spaceMux, nil)
	if err != nil {
		return nil, err
	}
	return &s4wave_sobject.MountSharedObjectBodyResponse{
		Result: &s4wave_sobject.MountSharedObjectBodyResponse_ResourceId{ResourceId: id},
	}, nil
}

type mockAssetsSpaceServer struct {
	s4wave_space.SRPCSpaceResourceServiceServer
	mount  *resource_world.Mount
	engine world.Engine
}

func (s *mockAssetsSpaceServer) AccessWorld(ctx context.Context, _ *s4wave_space.AccessWorldRequest) (*s4wave_space.AccessWorldResponse, error) {
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	engRes := s.mount.NewEngineResource(s.engine, nil)
	id, err := client.AddResource(engRes.GetMux(), engRes.Close)
	if err != nil {
		engRes.Close()
		return nil, err
	}
	return &s4wave_space.AccessWorldResponse{ResourceId: id}, nil
}

type getBlockBarrierInvoker struct {
	next    srpc.Invoker
	barrier *twoSpaceBarrier
	calls   *atomic.Int32
}

func (g *getBlockBarrierInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	if methodID == "GetBlock" {
		g.calls.Add(1)
		g.barrier.wait(strm.Context())
	}
	return g.next.InvokeMethod(serviceID, methodID, strm)
}

func TestOpenPluginUnixFSConcurrentSpacesDoNotFireReleasedEarly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// Seed a real World with one manifest store and one manifest holding an empty assets UnixFS tree.
	wtb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()

	const storeKey = "manifests/store"
	const manifestKey = "manifests/test-plugin"
	tx, err := wtb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	storeObj, _, err := world.CreateWorldObject(ctx, tx, storeKey, func(_ *block.Cursor) error { return nil })
	world.ReleaseObjectState(storeObj)
	if err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tx, storeKey, bldr_manifest_world.ManifestStoreTypeID); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	manifestObj, _, err := world.CreateWorldObject(ctx, tx, manifestKey, func(bcs *block.Cursor) error {
		return bldr_manifest.CreateManifestWithWriters(
			ctx,
			bcs,
			&bldr_manifest.Manifest{Meta: &bldr_manifest.ManifestMeta{ManifestId: "test-plugin"}},
			nil,
			nil,
			nil,
		)
	})
	if err != nil {
		world.ReleaseObjectState(manifestObj)
		tx.Discard()
		t.Fatal(err)
	}
	manifestObjRef, _, err := manifestObj.GetRootRef(ctx)
	world.ReleaseObjectState(manifestObj)
	if err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tx, manifestKey, bldr_manifest_world.ManifestTypeID); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.SetGraphQuad(ctx, bldr_manifest_world.NewManifestQuad(storeKey, manifestKey, "test-plugin")); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	manifestRoot := manifestObjRef.GetRootRef().GetHash().MarshalString()

	// Serve a mock daemon over Unix socket exposing two Spaces that both hold manifestRoot.
	// Hold GetBlock at a 2-party barrier so both concurrent Space probes succeed together.
	spaceMux := srpc.NewMux()
	if err := s4wave_space.SRPCRegisterSpaceResourceService(spaceMux, &mockAssetsSpaceServer{
		mount:  resource_world.NewMount(wtb.Logger, wtb.Bus, nil),
		engine: wtb.Engine,
	}); err != nil {
		t.Fatal(err)
	}
	soMux := srpc.NewMux()
	if err := s4wave_sobject.SRPCRegisterSharedObjectResourceService(soMux, &mockAssetsSOServer{spaceMux: spaceMux}); err != nil {
		t.Fatal(err)
	}
	sessMux := srpc.NewMux()
	if err := s4wave_session.SRPCRegisterSessionResourceService(sessMux, &mockAssetsSessionServer{
		spaces: []string{"space-a", "space-b"},
		soMux:  soMux,
	}); err != nil {
		t.Fatal(err)
	}
	rootMux := srpc.NewMux()
	if err := s4wave_root.SRPCRegisterRootResourceService(rootMux, &mockAssetsRootServer{sessionMux: sessMux}); err != nil {
		t.Fatal(err)
	}

	barrier := newTwoSpaceBarrier(2)
	var getBlockCalls atomic.Int32
	resSrv := resource_server.NewFilteredResourceServer(rootMux, func(next srpc.Invoker) srpc.Invoker {
		return &getBlockBarrierInvoker{next: next, barrier: barrier, calls: &getBlockCalls}
	}, "")
	daemonMux := srpc.NewMux()
	if err := resSrv.Register(daemonMux); err != nil {
		t.Fatal(err)
	}
	srpcSrv := srpc.NewServer(daemonMux)

	sockDir, err := os.MkdirTemp("/tmp", "sw-assets-p6-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "daemon.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				mc, merr := srpc.NewMuxedConn(c, false, nil)
				if merr != nil {
					_ = c.Close()
					return
				}
				_ = srpcSrv.AcceptMuxedConn(ctx, mc)
			}(conn)
		}
	}()

	ctrl, err := NewPluginAssetsController(nil, "unix://"+sockPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	var releasedCount atomic.Int32
	handle, cleanup, err := ctrl.openPluginUnixFS(
		ctx,
		"plugin-assets/test-plugin",
		bldr_plugin.PluginAssetsFsIdPrefix,
		manifestRoot,
		func() { releasedCount.Add(1) },
	)
	if err != nil {
		t.Fatalf("openPluginUnixFS failed: %v", err)
	}
	if handle == nil {
		t.Fatal("openPluginUnixFS returned nil handle")
	}
	if got := getBlockCalls.Load(); got != 2 {
		cleanup()
		t.Fatalf("expected both Space probes to reach GetBlock concurrently, got %d calls", got)
	}

	// Draining the losing Space probe must NOT have fired the caller's released callback.
	if got := releasedCount.Load(); got != 0 {
		cleanup()
		t.Fatalf("released callback fired %d time(s) before winner handle was released", got)
	}

	// Releasing the winner handle via cleanup must fire released exactly once.
	cleanup()
	if got := releasedCount.Load(); got != 1 {
		t.Fatalf("released callback fired %d time(s) after cleanup, want 1", got)
	}
}
