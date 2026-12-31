package resource_root_test

import (
	"context"
	"fmt"
	"slices"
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

// expectSessions fails unless the only listed Session is e's, unchanged.
func (e *spaceEnv) expectSessions(t *testing.T) {
	t.Helper()
	list, err := e.sessCtrl.ListSessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].GetSessionIndex() != e.sessIdx || !list[0].GetSessionRef().EqualVT(e.sessRef) {
		t.Fatalf("sessions = %v, want only %v", list, e.sessRef)
	}
}

// TestSpaceMountsReleaseInAnyOrder opens one Space through two clients and
// releases them in both orders. The one left keeps working, the last one leaves
// nothing mounted, and the Space opens again with what both wrote.
func TestSpaceMountsReleaseInAnyOrder(t *testing.T) {
	e := newSpaceEnv(t)
	ctx := t.Context()
	first, second := e.connect(t), e.connect(t)
	for round, order := range [][2]int{{0, 1}, {1, 0}} {
		// Write through both mounts.
		mounts := []*spaceMount{e.mountSpace(t, first), e.mountSpace(t, second)}
		e.waitHandles(t, 10)
		for i, m := range mounts {
			if err := useWorld(ctx, m.engine, fmt.Sprintf("object/%d/%d", round, i)); err != nil {
				t.Fatal(err)
			}
		}

		// Release one and use the other.
		mounts[order[0]].release()
		e.waitHandles(t, 6)
		e.waitMounts(t, 3)
		if err := useWorld(ctx, mounts[order[1]].engine, fmt.Sprintf("object/%d/left", round)); err != nil {
			t.Fatalf("order %v: the mount left stopped working: %v", order, err)
		}

		// Release the other, which leaves the two clients' roots.
		mounts[order[1]].release()
		e.waitHandles(t, 2)
		e.waitMounts(t, 0)
		e.expectSessions(t)
	}

	// Open the Space again.
	m := e.mountSpace(t, first)
	defer m.release()
	ws := world.NewEngineWorldState(m.engine, false)
	for _, key := range []string{"object/0/0", "object/0/1", "object/0/left", "object/1/0", "object/1/1", "object/1/left"} {
		obj, err := world.MustGetObject(ctx, ws, key)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("%s after reopening: %v", key, err)
		}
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

// TestFailedAdmissionChangesNothing refuses mounts of a Session and a Space
// that do not exist. The Session list, the Space list, the mounts and the
// handles must stay as they were.
func TestFailedAdmissionChangesNothing(t *testing.T) {
	// Open the Space once.
	e := newSpaceEnv(t)
	client := e.connect(t)
	m := e.mountSpace(t, client)
	rootClient, err := client.AccessRootResource().GetClient()
	if err != nil {
		t.Fatal(err)
	}
	root := s4wave_root.NewSRPCRootResourceServiceClient(rootClient)
	sess := s4wave_session.NewSRPCSessionResourceServiceClient(m.sessionClient)
	account, provider := e.sessRef.CloneVT(), e.sessRef.CloneVT()
	account.ProviderResourceRef.ProviderAccountId = "01j00000000000000000000999"
	provider.ProviderResourceRef.ProviderId = "nobody"

	// Refuse each mount.
	for name, mount := range map[string]func(ctx context.Context) (bool, error){
		"account": func(ctx context.Context) (bool, error) {
			resp, err := root.MountSession(ctx, &s4wave_root.MountSessionRequest{SessionRef: account})
			return resp.GetResourceId() != 0, err
		},
		"provider": func(ctx context.Context) (bool, error) {
			resp, err := root.MountSession(ctx, &s4wave_root.MountSessionRequest{SessionRef: provider})
			return resp.GetResourceId() != 0, err
		},
		"session index": func(ctx context.Context) (bool, error) {
			resp, err := root.MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: e.sessIdx + 1})
			return resp.GetResourceId() != 0 || !resp.GetNotFound(), err
		},
		"space": func(ctx context.Context) (bool, error) {
			resp, err := sess.MountSharedObject(ctx, &s4wave_session.MountSharedObjectRequest{SharedObjectId: "01j0000000000000000000000z"})
			return resp.GetResourceId() != 0 || resp.GetHealth().GetStatus() != sobject.SharedObjectHealthStatus_SHARED_OBJECT_HEALTH_STATUS_CLOSED, err
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		admitted, err := mount(ctx)
		cancel()
		if admitted {
			t.Fatalf("%s: admitted, %v", name, err)
		}
		e.waitHandles(t, 5)
		e.waitMounts(t, 3)
		e.expectSessions(t)
	}

	// List the one Space still, and use it.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	list, err := sess.WatchResourcesList(ctx, &s4wave_session.WatchResourcesListRequest{})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := list.Recv()
	if err != nil || len(resp.GetSpacesList()) != 1 {
		t.Fatalf("spaces = %v, %v, want one", resp, err)
	}
	if err := useWorld(ctx, m.engine, "after"); err != nil {
		t.Fatal(err)
	}
}

// TestSpaceWatchResumesOneObject interrupts the change stream of one object and
// resumes it. Commits to other objects reach neither stream, the missed commit
// arrives once, and a released handle cannot resume.
func TestSpaceWatchResumesOneObject(t *testing.T) {
	// Create the object and follow it.
	e := newSpaceEnv(t)
	m := e.mountSpace(t, e.connect(t))
	ctx := t.Context()
	if err := useWorld(ctx, m.engine, "watched"); err != nil {
		t.Fatal(err)
	}
	seqno, err := m.engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	interest, err := world.NewNamedInterest([]string{"watched"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	type change struct {
		seqno   uint64
		unknown bool
		keys    []string
	}
	follow := func(engine world.Engine, after uint64) (<-chan change, <-chan error, func()) {
		ctx, cancel := context.WithCancel(ctx)
		changes, done := make(chan change, 16), make(chan error, 1)
		go func() {
			done <- world.WatchInterestedChanges(ctx, engine, after, interest, func(seqno uint64, set *world.ChangeSet) error {
				changes <- change{seqno, set.Unknown, set.Keys}
				return nil
			})
		}()
		t.Cleanup(cancel)
		return changes, done, func() { cancel(); <-done }
	}
	touch := func() uint64 {
		t.Helper()
		ws := world.NewEngineWorldState(m.engine, true)
		obj, err := world.MustGetObject(ctx, ws, "watched")
		if err != nil {
			t.Fatal(err)
		}
		defer world.ReleaseObjectState(obj)
		if _, err := obj.IncrementRev(ctx); err != nil {
			t.Fatal(err)
		}
		seqno, err := m.engine.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return seqno
	}
	expect := func(changes <-chan change, want uint64) {
		t.Helper()
		select {
		case got := <-changes:
			if got.unknown || got.seqno < want || !slices.Equal(got.keys, []string{"watched"}) {
				t.Fatalf("change = %+v, want watched at %d", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no change at %d", want)
		}
	}
	quiet := func(changes <-chan change) {
		t.Helper()
		select {
		case got := <-changes:
			t.Fatalf("unexpected change %+v", got)
		case <-time.After(200 * time.Millisecond):
		}
	}

	// Interrupt the stream after an unrelated commit.
	changes, _, stop := follow(m.engine, seqno)
	if err := useWorld(ctx, m.engine, "other"); err != nil {
		t.Fatal(err)
	}
	quiet(changes)
	stop()

	// Change the object and another one while no stream runs, then resume.
	missed := touch()
	if err := useWorld(ctx, m.engine, "another"); err != nil {
		t.Fatal(err)
	}
	changes, _, stop = follow(m.engine, seqno)
	expect(changes, missed)
	quiet(changes)
	if err := useWorld(ctx, m.engine, "unrelated"); err != nil {
		t.Fatal(err)
	}
	quiet(changes)
	expect(changes, touch())
	stop()

	// Refuse to resume through the handle once it is released.
	m.engine.Release()
	e.waitHandles(t, 4)
	changes, ended, _ := follow(m.engine, seqno)
	select {
	case <-ended:
		quiet(changes)
	case <-time.After(10 * time.Second):
		t.Fatal("a released handle resumed")
	}
}
