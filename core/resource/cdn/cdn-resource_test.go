package resource_cdn

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/core/provider"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	s4wave_cdn "github.com/s4wave/spacewave/sdk/cdn"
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
