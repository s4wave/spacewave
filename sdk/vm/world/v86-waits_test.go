package s4wave_vm_world

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	unixfs_v86fs "github.com/s4wave/spacewave/db/unixfs/v86fs"
	"github.com/s4wave/spacewave/db/world"
	db_world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	"github.com/sirupsen/logrus"
)

// newCdnImageResolver returns a resolver and the key of an image whose assets
// come from a CDN Space that handler serves.
func newCdnImageResolver(t *testing.T, handler http.HandlerFunc) (*v86MountResolver, string) {
	// Serve the CDN from the test.
	t.Helper()
	ctx := t.Context()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	// Create an image that reads its assets from the CDN Space.
	wtb, err := db_world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wtb.Release)
	ws := world.NewEngineWorldState(wtb.Engine, true)
	const imageKey = "vm/image/test"
	obj, _, err := world.CreateWorldObject(ctx, ws, imageKey, func(bcs *block.Cursor) error {
		bcs.SetBlock(&s4wave_vm.V86Image{
			Platform:  "v86",
			CdnSource: &s4wave_vm.VmImageCdnSource{SpaceId: "01kq00000000000000000000aa", ObjectKey: "image"},
		}, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	resolver := newV86MountResolver(ctx, logrus.NewEntry(logrus.New()), wtb.Bus, ws, "vm/test")
	resolver.cdnBaseURL = srv.URL
	return resolver, imageKey
}

// waitResult fails the test unless done receives a result.
func waitResult(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal(what)
		return nil
	}
}

// TestV86CdnMountWaitsEndWithTheirCallers checks that callers share the mount of
// a CDN that does not answer, that each leaves when its call ends, and that
// release stops the mount.
func TestV86CdnMountWaitsEndWithTheirCallers(t *testing.T) {
	// Serve a CDN that never answers.
	var requests atomic.Int32
	requested := make(chan struct{}, 16)
	stop := make(chan struct{})
	resolver, imageKey := newCdnImageResolver(t, func(_ http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		requested <- struct{}{}
		select {
		case <-req.Context().Done():
		case <-stop:
		}
	})
	defer close(stop)

	// Ask for one asset twice, then cancel both calls.
	callCtx, callCancel := context.WithCancel(t.Context())
	defer callCancel()
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := resolver.openImageAsset(callCtx, imageKey, s4wave_vm.PredV86ImageKernel)
			done <- err
		}()
	}
	<-requested
	callCancel()
	for range 2 {
		if err := waitResult(t, "a canceled call still waits for the CDN", done); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled call returned %v", err)
		}
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("the CDN received %d requests for one mount", n)
	}

	// Release cancels the mount that is still running.
	released := make(chan error, 1)
	go func() {
		resolver.release()
		released <- nil
	}()
	_ = waitResult(t, "release still waits for the CDN", released)
	if _, err := resolver.mountCdnWorld(t.Context(), "01kq00000000000000000000aa"); !errors.Is(err, context.Canceled) {
		t.Fatalf("mount after release returned %v", err)
	}
}

// TestV86CdnMountRetriesAfterFailure checks that a failed mount is not kept.
func TestV86CdnMountRetriesAfterFailure(t *testing.T) {
	// Serve a CDN that refuses every request.
	var requests atomic.Int32
	resolver, imageKey := newCdnImageResolver(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	})
	defer resolver.release()

	// Each call reports the failure of a request of its own.
	var seen int32
	for range 2 {
		if _, err := resolver.openImageAsset(t.Context(), imageKey, s4wave_vm.PredV86ImageKernel); err == nil {
			t.Fatal("mounted a CDN that refuses requests")
		}
		n := requests.Load()
		if n == seen {
			t.Fatal("a call after a failed mount did not ask the CDN again")
		}
		seen = n
	}
}

// stalledObjectWorld stalls every object lookup until resume closes.
type stalledObjectWorld struct {
	world.WorldState
	// looking receives a value for each lookup that stalls.
	looking chan struct{}
	// resume lets the lookups continue.
	resume chan struct{}
}

// GetObject stalls, then reports a missing object.
func (w *stalledObjectWorld) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	w.looking <- struct{}{}
	<-w.resume
	return nil, false, nil
}

// TestV86HomeMountWaitEndsWithItsCall checks that an execution that waits for
// another one to set up the home mount leaves when its call ends.
func TestV86HomeMountWaitEndsWithItsCall(t *testing.T) {
	// Stall one execution while it sets up the home mount.
	ws := &stalledObjectWorld{looking: make(chan struct{}, 2), resume: make(chan struct{})}
	le := logrus.NewEntry(logrus.New())
	res := newV86Resource(le, "vm/test", ws, nil, unixfs_v86fs.NewServer(le, nil), nil)
	first := make(chan error, 1)
	go func() {
		_, err := res.acquireHomeMount(context.Background())
		first <- err
	}()
	<-ws.looking
	defer func() {
		close(ws.resume)
		<-first
	}()

	// Cancel a second execution that waits behind it.
	callCtx, callCancel := context.WithCancel(t.Context())
	second := make(chan error, 1)
	go func() {
		_, err := res.acquireHomeMount(callCtx)
		second <- err
	}()
	callCancel()
	if err := waitResult(t, "a canceled execution still waits for the home mount", second); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled execution returned %v", err)
	}
}
