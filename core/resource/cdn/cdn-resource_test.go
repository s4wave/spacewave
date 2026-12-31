package resource_cdn

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/provider"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	resource "github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_cdn "github.com/s4wave/spacewave/sdk/cdn"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"github.com/sirupsen/logrus"
)

// stubCdnSpaceBody implements space.SpaceSharedObjectBody for CDN mount teardown tests.
type stubCdnSpaceBody struct {
	space.SpaceSharedObjectBody
	spaceID string
}

// GetSharedObjectRef returns a SharedObjectRef carrying b.spaceID.
func (b *stubCdnSpaceBody) GetSharedObjectRef() *sobject.SharedObjectRef {
	return &sobject.SharedObjectRef{
		BlockStoreId:        "cdn-block-store",
		ProviderResourceRef: &provider.ProviderResourceRef{Id: b.spaceID},
	}
}

// cdnTestResourceCtx captures AddResource release callbacks and optionally fails registration.
type cdnTestResourceCtx struct {
	resource_server.ResourceClientContext
	addErr          error
	callReleaseOnEr bool
	release         func()
}

// AddResource stores releaseFn and returns addErr when configured.
func (c *cdnTestResourceCtx) AddResource(_ srpc.Invoker, releaseFn func()) (uint32, error) {
	c.release = releaseFn
	if c.addErr != nil {
		if c.callReleaseOnEr && releaseFn != nil {
			releaseFn()
		}
		return 0, c.addErr
	}
	return 1, nil
}

// TestMountCdnSpaceReleaseClosesSpaceServicesBeforeEngineRelease verifies that
// releasing a mounted CDN Space invokes SpaceServiceRegistrar OnClose hooks
// before releasing the underlying WorldEngine, and that repeated release calls
// never double-release either callback.
func TestMountCdnSpaceReleaseClosesSpaceServicesBeforeEngineRelease(t *testing.T) {
	// Register a SpaceServiceRegistrar hook scoped to this test's CDN Space ID.
	const spaceID = "cdn-space-teardown-release"
	var events []string
	unreg := resource_space.RegisterSpaceServiceRegistrar(func(r *resource_space.SpaceResource, _ srpc.Mux) error {
		if r.GetSpaceID() != spaceID {
			return nil
		}
		r.OnClose(func() {
			events = append(events, "service-close")
		})
		return nil
	})
	defer unreg()

	// Mount the CDN Space with a tracked engine release callback.
	resCtx := &cdnTestResourceCtx{}
	ctx := resource_server.WithResourceClientContext(t.Context(), resCtx)
	cdnRes := &CdnResource{
		le: logrus.NewEntry(logrus.StandardLogger()),
		openSpaceBodyFn: func(_ context.Context) (space.SpaceSharedObjectBody, func(), error) {
			return &stubCdnSpaceBody{spaceID: spaceID}, func() {
				events = append(events, "engine-release")
			}, nil
		},
	}
	resp, err := cdnRes.MountCdnSpace(ctx, &s4wave_cdn.MountCdnSpaceRequest{})
	if err != nil {
		t.Fatalf("MountCdnSpace() error = %v", err)
	}
	if resp.GetResourceId() != 1 || resCtx.release == nil {
		t.Fatalf("expected resource id 1 and release callback, got id=%d release=%v", resp.GetResourceId(), resCtx.release != nil)
	}
	if len(events) != 0 {
		t.Fatalf("teardown ran before resource release: %v", events)
	}

	// Invoke the actual release callback twice and verify ordered, single teardown.
	resCtx.release()
	resCtx.release()
	want := []string{"service-close", "engine-release"}
	if !slices.Equal(events, want) {
		t.Fatalf("release order = %v, want %v", events, want)
	}
}

// TestMountCdnSpaceAddResourceErrorClosesSpaceServicesWithoutDoubleRelease verifies
// that an AddResource failure runs SpaceResource.Close before engine release once,
// even if AddResource itself also invoked the release callback before failing.
func TestMountCdnSpaceAddResourceErrorClosesSpaceServicesWithoutDoubleRelease(t *testing.T) {
	// Register a SpaceServiceRegistrar hook scoped to this test's CDN Space ID.
	const spaceID = "cdn-space-teardown-err"
	wantErr := errors.New("add resource failed")
	for _, callReleaseInAdd := range []bool{false, true} {
		var events []string
		unreg := resource_space.RegisterSpaceServiceRegistrar(func(r *resource_space.SpaceResource, _ srpc.Mux) error {
			if r.GetSpaceID() != spaceID {
				return nil
			}
			r.OnClose(func() {
				events = append(events, "service-close")
			})
			return nil
		})
		resCtx := &cdnTestResourceCtx{
			addErr:          wantErr,
			callReleaseOnEr: callReleaseInAdd,
		}
		ctx := resource_server.WithResourceClientContext(t.Context(), resCtx)
		cdnRes := &CdnResource{
			le: logrus.NewEntry(logrus.StandardLogger()),
			openSpaceBodyFn: func(_ context.Context) (space.SpaceSharedObjectBody, func(), error) {
				return &stubCdnSpaceBody{spaceID: spaceID}, func() {
					events = append(events, "engine-release")
				}, nil
			},
		}

		// Verify MountCdnSpace returns the error and tears down once in order.
		_, err := cdnRes.MountCdnSpace(ctx, &s4wave_cdn.MountCdnSpaceRequest{})
		unreg()
		if !errors.Is(err, wantErr) {
			t.Fatalf("callReleaseInAdd=%v: error = %v, want %v", callReleaseInAdd, err, wantErr)
		}
		want := []string{"service-close", "engine-release"}
		if !slices.Equal(events, want) {
			t.Fatalf("callReleaseInAdd=%v: teardown order = %v, want %v", callReleaseInAdd, events, want)
		}
	}
}

// engineCdnSpaceBody is a CDN Space body over a World engine.
type engineCdnSpaceBody struct {
	stubCdnSpaceBody
	engine world.Engine
}

// GetSharedObject returns no object.
func (b *engineCdnSpaceBody) GetSharedObject() sobject.SharedObject { return nil }

// GetWorldEngine returns the engine.
func (b *engineCdnSpaceBody) GetWorldEngine() world.Engine { return b.engine }

// GetWorldEngineID returns the engine's ID.
func (b *engineCdnSpaceBody) GetWorldEngineID() string { return "cdn/" + b.spaceID }

// GetWorldEngineBucketID returns the engine's bucket.
func (b *engineCdnSpaceBody) GetWorldEngineBucketID() string { return b.spaceID }

// TestMountCdnSpaceWorldOutlivesSpaceHandle releases a CDN Space while its World
// is still open. The World must keep working until its own release, which closes
// the engine.
func TestMountCdnSpaceWorldOutlivesSpaceHandle(t *testing.T) {
	// Serve a CDN Space over a real World engine.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	cursor := bucket_lookup.NewCursor(ctx, nil, le, nil, block_mock.NewMockStore(0), nil, nil, nil, nil)
	engine, err := world_block.NewEngine(ctx, le, cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	cdnRes := &CdnResource{le: le, openSpaceBodyFn: func(context.Context) (space.SpaceSharedObjectBody, func(), error) {
		return &engineCdnSpaceBody{stubCdnSpaceBody{spaceID: "cdn-space-world"}, engine}, func() {
			_ = engine.Close()
			close(closed)
		}, nil
	}}
	root, mux := srpc.NewMux(), srpc.NewMux()
	if err := s4wave_cdn.SRPCRegisterCdnResourceService(root, cdnRes); err != nil {
		t.Fatal(err)
	}
	if err := resource_server.NewResourceServer(root, "").Register(mux); err != nil {
		t.Fatal(err)
	}
	client, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()

	// Open the Space and its World.
	rootClient, err := client.AccessRootResource().GetClient()
	if err != nil {
		t.Fatal(err)
	}
	mounted, err := s4wave_cdn.NewSRPCCdnResourceServiceClient(rootClient).MountCdnSpace(ctx, &s4wave_cdn.MountCdnSpaceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	spaceRef := client.CreateResourceReference(mounted.GetResourceId())
	spaceClient, err := spaceRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	access, err := s4wave_space.NewSRPCSpaceResourceServiceClient(spaceClient).AccessWorld(ctx, &s4wave_space.AccessWorldRequest{})
	if err != nil {
		t.Fatal(err)
	}
	remote, err := sdk_world_engine.NewSDKEngine(client, client.CreateResourceReference(access.GetResourceId()))
	if err != nil {
		t.Fatal(err)
	}

	// Release the Space, and use the World.
	spaceRef.Release()
	select {
	case <-closed:
		t.Fatal("the engine closed under an open World")
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := remote.GetSeqno(ctx); err != nil {
		t.Fatal(err)
	}

	// Release the World, which closes the engine.
	remote.Release()
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("the engine stayed open")
	}
}
