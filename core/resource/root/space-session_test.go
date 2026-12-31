package resource_root_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_root "github.com/s4wave/spacewave/core/resource/root"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/core/sobject"
	space "github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/world"
	resource "github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_sobject "github.com/s4wave/spacewave/sdk/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// spaceEnv serves a root with one registered local Session holding one Space.
type spaceEnv struct {
	tb       *testbed.Testbed
	server   *resource_server.ResourceServer
	invoker  srpc.Invoker
	sessCtrl session.SessionController
	sessRef  *session.SessionRef
	sessIdx  uint32
	spaceID  string
}

// newSpaceEnv starts the providers, the Session and the Space.
func newSpaceEnv(t *testing.T) *spaceEnv {
	// Start the controllers a mounted Space needs.
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world.NewEngineFactory(tb.Bus, space_world.OpTypes{}))
	for _, dir := range []resolver.LoadControllerWithConfig{
		resolver.NewLoadControllerWithConfig(&session_controller.Config{VolumeId: tb.EngineVolumeID}),
		resolver.NewLoadControllerWithConfig(&provider_local.Config{ProviderId: "local", PeerId: tb.Volume.GetPeerID().String(), StorageId: tb.StorageID}),
		resolver.NewLoadControllerWithConfig(&space_sobject.Config{}),
	} {
		_, ref, err := tb.Bus.AddDirective(ctx, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ref.Release)
	}

	// Register one Session.
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, "local", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	sessCtrl, sessCtrlRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessCtrlRef.Release)
	sessRef, err := prov.(*provider_local.Provider).CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	entry, err := sessCtrl.RegisterSession(ctx, sessRef, &session.SessionMetadata{ProviderId: "local", ProviderAccountId: accountID})
	if err != nil {
		t.Fatal(err)
	}

	// Create one Space in its account.
	acc, accRef, err := provider.ExAccessProviderAccount(ctx, tb.Bus, "local", accountID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer accRef.Release()
	soProv, err := sobject.GetSharedObjectProviderAccountFeature(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := space.NewSharedObjectMeta("Space")
	if err != nil {
		t.Fatal(err)
	}
	created, err := soProv.CreateSharedObject(ctx, "01j0000000000000000000000a", meta, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Serve the root resource.
	rootSrv := resource_root.NewCoreRootServer(le, tb.Bus, nil, nil)
	t.Cleanup(rootSrv.Close)
	rootMux := srpc.NewMux()
	if err := rootSrv.Register(rootMux); err != nil {
		t.Fatal(err)
	}
	server := resource_server.NewResourceServer(rootMux, "")
	mux := srpc.NewMux()
	if err := server.Register(mux); err != nil {
		t.Fatal(err)
	}
	return &spaceEnv{
		tb: tb, server: server, invoker: mux, sessCtrl: sessCtrl,
		sessRef: sessRef, sessIdx: entry.GetSessionIndex(),
		spaceID: created.GetProviderResourceRef().GetId(),
	}
}

// connect opens a resource client of its own.
func (e *spaceEnv) connect(t *testing.T) *resource_client.Client {
	t.Helper()
	conn := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(e.invoker)))
	client, err := resource_client.NewClient(t.Context(), resource.NewSRPCResourceServiceClient(conn))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Release)
	return client
}

// open returns the RPC client of the resource with id and its reference.
func open(t *testing.T, client *resource_client.Client, id uint32) (srpc.Client, resource_client.ResourceRef) {
	t.Helper()
	ref := client.CreateResourceReference(id)
	conn, err := ref.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	return conn, ref
}

// spaceMount holds the handles of one opened Space.
type spaceMount struct {
	client                    *resource_client.Client
	session, object, body     resource_client.ResourceRef
	sessionClient, bodyClient srpc.Client
	engine                    *sdk_world_engine.SDKEngine
}

// mountSpace opens the Session, the Space and its World through client.
func (e *spaceEnv) mountSpace(t *testing.T, client *resource_client.Client) *spaceMount {
	// Open the Session.
	t.Helper()
	ctx := t.Context()
	rootClient, err := client.AccessRootResource().GetClient()
	if err != nil {
		t.Fatal(err)
	}
	m := &spaceMount{client: client}
	sess, err := s4wave_root.NewSRPCRootResourceServiceClient(rootClient).MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: e.sessIdx})
	if err != nil {
		t.Fatal(err)
	}
	m.sessionClient, m.session = open(t, client, sess.GetResourceId())

	// Open the Space.
	object, err := s4wave_session.NewSRPCSessionResourceServiceClient(m.sessionClient).MountSharedObject(ctx, &s4wave_session.MountSharedObjectRequest{SharedObjectId: e.spaceID})
	if err != nil || object.GetResourceId() == 0 {
		t.Fatalf("mount shared object: %v %v", object, err)
	}
	var objectClient srpc.Client
	objectClient, m.object = open(t, client, object.GetResourceId())
	body, err := s4wave_sobject.NewSRPCSharedObjectResourceServiceClient(objectClient).MountSharedObjectBody(ctx, &s4wave_sobject.MountSharedObjectBodyRequest{})
	if err != nil || body.GetResourceId() == 0 {
		t.Fatalf("mount body: %v %v", body, err)
	}
	m.bodyClient, m.body = open(t, client, body.GetResourceId())

	// Open its World.
	access, err := s4wave_space.NewSRPCSpaceResourceServiceClient(m.bodyClient).AccessWorld(ctx, &s4wave_space.AccessWorldRequest{})
	if err != nil {
		t.Fatal(err)
	}
	m.engine, err = sdk_world_engine.NewSDKEngine(client, client.CreateResourceReference(access.GetResourceId()))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// release releases every handle, the outermost first.
func (m *spaceMount) release() {
	m.session.Release()
	m.object.Release()
	m.body.Release()
	m.engine.Release()
}

// useWorld commits an object through engine and reads it back.
func useWorld(ctx context.Context, engine world.Engine, key string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ws := world.NewEngineWorldState(engine, true)
	obj, err := ws.CreateObject(ctx, key, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	obj, err = world.MustGetObject(ctx, ws, key)
	world.ReleaseObjectState(obj)
	return err
}

// waitMounts waits until want Session and Space mounts are on the bus.
func (e *spaceEnv) waitMounts(t *testing.T, want int) {
	t.Helper()
	var got []string
	for range 200 {
		got = nil
		for _, di := range e.tb.Bus.GetDirectives() {
			switch name := di.GetDirective().GetName(); name {
			case "MountSession", "MountSharedObject", "MountSharedObjectBody":
				got = append(got, name)
			}
		}
		if len(got) == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("mounts = %v, want %d", got, want)
}

// waitHandles waits until the clients hold want resource handles.
func (e *spaceEnv) waitHandles(t *testing.T, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if got := e.server.WaitTrackedResourceCount(ctx, want); got != want {
		t.Fatalf("%d resource handles, want %d", got, want)
	}
}

// TestSpaceWorldOutlivesItsSpaceHandle releases the handles a World was opened
// through while no one else has the Space open. The World, then a transaction
// opened through it, must keep working until its own release, which unmounts
// the Space.
func TestSpaceWorldOutlivesItsSpaceHandle(t *testing.T) {
	e := newSpaceEnv(t)
	ctx := t.Context()
	client := e.connect(t)
	for _, created := range []bool{false, true} {
		// Open the World through an opened or a just created Space.
		m := e.mountSpace(t, client)
		if created {
			resp, err := s4wave_session.NewSRPCSessionResourceServiceClient(m.sessionClient).CreateSpace(ctx, &s4wave_session.CreateSpaceRequest{SpaceName: "Created"})
			if err != nil {
				t.Fatal(err)
			}
			m.release()
			_, m.body = open(t, client, resp.GetSharedObjectBodyResourceId())
			_, m.object = open(t, client, resp.GetMountedSharedObject().GetResourceId())
			m.engine, err = sdk_world_engine.NewSDKEngine(client, client.CreateResourceReference(resp.GetSpaceWorldResourceId()))
			if err != nil {
				t.Fatal(err)
			}
		}
		m.session.Release()
		m.object.Release()
		m.body.Release()
		e.waitHandles(t, 2)
		time.Sleep(200 * time.Millisecond)
		if err := useWorld(ctx, m.engine, "outlives"); err != nil {
			t.Fatalf("created %v: the World stopped working with its Space handle: %v", created, err)
		}

		// Read through a transaction after the World's own release.
		tx, err := m.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		m.engine.Release()
		e.waitHandles(t, 2)
		time.Sleep(200 * time.Millisecond)
		obj, err := world.MustGetObject(ctx, tx, "outlives")
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("created %v: the transaction stopped working with its World handle: %v", created, err)
		}
		tx.Discard()
		e.waitHandles(t, 1)
		e.waitMounts(t, 0)
	}
}
