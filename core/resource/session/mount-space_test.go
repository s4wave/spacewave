package resource_session_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	storage_inmem "github.com/s4wave/spacewave/bldr/storage/inmem"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/core/sobject"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/testbed"
)

// mountBodyObserver records the first MountSharedObjectBody directive matching
// targetID without resolving it, so a test can observe it go idle before
// space/sobject starts.
type mountBodyObserver struct {
	// targetID is the SharedObject ID to capture.
	targetID string
	// once closes seen on the first matching directive.
	once sync.Once
	// seen closes once inst is populated.
	seen chan struct{}
	// inst holds the captured MountSharedObjectBody directive instance.
	inst directive.Instance
}

// HandleDirective captures the matching MountSharedObjectBody directive instance.
func (o *mountBodyObserver) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(sobject.MountSharedObjectBody)
	if !ok || dir.MountSharedObjectBodyRef().GetProviderResourceRef().GetId() != o.targetID {
		return nil, nil
	}
	o.once.Do(func() {
		o.inst = di
		close(o.seen)
	})
	return nil, nil
}

// TestMountSpaceWaitsForStartingSpaceBodyHandler checks that MountSpace waits
// for space/sobject when mounting a Space body even if the directive goes idle
// before the controller attaches, while still failing immediately for an
// unsupported body type.
func TestMountSpaceWaitsForStartingSpaceBodyHandler(t *testing.T) {
	// Bound the test.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// Start a testbed with provider and session controllers, registering
	// space/sobject's factory without loading the controller yet.
	st := storage_inmem.NewInmemStorage("default")
	tb, err := testbed.Default(ctx, testbed.WithStorages(st))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world.NewEngineFactory(tb.Bus, space_world.OpTypes{}))

	// Load the session controller and local provider.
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

	// Wait for the provider and session controller, then create a Space and an
	// unsupported SharedObject on the account.
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, providerID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	sessCtrl, sessCtrlLookupRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessCtrlLookupRef.Release)
	env := &testEnv{
		tb:       tb,
		storage:  st,
		prov:     prov.(*provider_local.Provider),
		sessCtrl: sessCtrl,
	}
	sessRef, _ := env.createSession(ctx, t)
	acc := env.accessAccount(ctx, t, sessRef)
	env.createSpaceOnAccount(ctx, t, acc, "Starting")
	if _, err := acc.CreateSharedObject(ctx, "unsupported-id", &sobject.SharedObjectMeta{
		BodyType: "weird-body",
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	sessRes := env.buildSessionResource(ctx, t, sessRef)
	t.Cleanup(sessRes.Close)

	// Mounting an unsupported body type must fail immediately without hanging.
	unsupportedCtx, unsupportedCancel := context.WithTimeout(ctx, 2*time.Second)
	defer unsupportedCancel()
	if _, release, err := sessRes.MountSpace(unsupportedCtx, "unsupported-id"); !errors.Is(err, sobject.ErrUnsupportedBodyType) {
		if release != nil {
			release()
		}
		t.Fatalf("MountSpace(unsupported) error = %v, want %v", err, sobject.ErrUnsupportedBodyType)
	}

	// Observe the Space body mount directive while space/sobject is still absent.
	const spaceID = "starting-id"
	observer := &mountBodyObserver{
		targetID: spaceID,
		seen:     make(chan struct{}),
	}
	removeObserver, err := tb.Bus.AddHandler(observer)
	if err != nil {
		t.Fatal(err)
	}
	defer removeObserver()

	// Start MountSpace before space/sobject is loaded.
	type mountResult struct {
		res     *resource_space.SpaceResource
		release func()
		err     error
	}
	doneCh := make(chan mountResult, 1)
	go func() {
		res, release, err := sessRes.MountSpace(ctx, spaceID)
		doneCh <- mountResult{res: res, release: release, err: err}
	}()

	// Wait until MountSharedObjectBody reaches the bus and goes idle with zero resolvers.
	select {
	case <-observer.seen:
	case res := <-doneCh:
		if res.release != nil {
			res.release()
		}
		t.Fatalf("MountSpace returned before observing directive: %v", res.err)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for MountSharedObjectBody directive: %v", ctx.Err())
	}
	var idleOnce sync.Once
	idleCh := make(chan struct{})
	removeIdle := observer.inst.AddIdleCallback(func(isIdle bool, _ []error) {
		if isIdle {
			idleOnce.Do(func() { close(idleCh) })
		}
	})
	defer removeIdle()
	select {
	case <-idleCh:
	case res := <-doneCh:
		if res.release != nil {
			res.release()
		}
		t.Fatalf("MountSpace returned before directive went idle: %v", res.err)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for MountSharedObjectBody to go idle: %v", ctx.Err())
	}

	// Load space/sobject only after the mount directive has gone idle.
	_, spaceCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(spaceCtrlRef.Release)

	// Verify MountSpace waits for space/sobject and returns a usable SpaceResource.
	select {
	case res := <-doneCh:
		if res.err != nil {
			t.Fatalf("MountSpace failed while space/sobject was starting: %v", res.err)
		}
		defer res.release()
		if res.res.GetWorldEngine() == nil {
			t.Fatal("mounted SpaceResource has nil WorldEngine")
		}
	case <-ctx.Done():
		t.Fatalf("MountSpace did not complete after space/sobject started: %v", ctx.Err())
	}
}

// _ is a type assertion.
var _ directive.Handler = (*mountBodyObserver)(nil)
