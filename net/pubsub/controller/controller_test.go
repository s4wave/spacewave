package pubsub_controller

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/pubsub"
	"github.com/sirupsen/logrus"
)

// testInstance is a directive instance whose references call their handler when
// released, as the last reference of a real directive does.
type testInstance struct {
	directive.Instance

	// handler is the handler of the last reference.
	handler directive.ReferenceHandler
	// disposeOnAdd disposes the directive before AddReference returns.
	disposeOnAdd bool
	// disposeCbs is the number of registered dispose callbacks.
	disposeCbs atomic.Int32
}

// AddReference returns a reference that calls cb when released.
func (i *testInstance) AddReference(_ context.Context, cb directive.ReferenceHandler, _ bool) directive.Reference {
	i.handler = cb
	if i.disposeOnAdd {
		cb.HandleInstanceDisposed(i)
	}
	return &testReference{i: i, cb: cb}
}

// AddDisposeCallback counts the callback until it is released.
func (i *testInstance) AddDisposeCallback(func()) func() {
	i.disposeCbs.Add(1)
	return func() { i.disposeCbs.Add(-1) }
}

// testReference is a reference to a testInstance.
type testReference struct {
	// i is the referenced instance.
	i *testInstance
	// cb receives the disposal.
	cb directive.ReferenceHandler
}

// Release disposes the instance.
func (r *testReference) Release() {
	r.cb.HandleInstanceDisposed(r.i)
}

// newTestController builds a controller without a bus.
func newTestController() *Controller {
	return NewController(logrus.NewEntry(logrus.New()), nil, controller.NewInfo("test", controller.MustParseVersion("0.0.1"), ""), "", "test", nil)
}

// TestCloseReleasesOutsideLock checks that closing the controller does not
// deadlock with the directive callbacks a release runs.
func TestCloseReleasesOutsideLock(t *testing.T) {
	// Watch several directives.
	c := newTestController()
	for range 3 {
		c.handleEstablishLink(t.Context(), &testInstance{})
	}

	// Close the controller.
	done := make(chan error, 1)
	go func() { done <- c.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closing the controller deadlocked")
	}
}

// TestDisposedDirectiveIsNotRetained checks that a directive disposed while the
// controller adds its reference leaves nothing behind.
func TestDisposedDirectiveIsNotRetained(t *testing.T) {
	c := newTestController()
	c.handleEstablishLink(t.Context(), &testInstance{disposeOnAdd: true})
	if n := len(c.cleanupRefs); n != 0 {
		t.Fatalf("the controller retains %d references to a disposed directive", n)
	}
}

// testPubSub counts its open subscriptions.
type testPubSub struct {
	pubsub.PubSub

	// open is the number of unreleased subscriptions.
	open atomic.Int32
}

// AddSubscription opens a counted subscription.
func (p *testPubSub) AddSubscription(context.Context, crypto.PrivKey, string) (pubsub.Subscription, error) {
	p.open.Add(1)
	return &testSubscription{p: p}, nil
}

// testSubscription is an open subscription of a testPubSub.
type testSubscription struct {
	pubsub.Subscription

	// p is the router of the subscription.
	p *testPubSub
	// released is set by the first Release.
	released atomic.Bool
}

// Release closes the subscription once.
func (s *testSubscription) Release() {
	if !s.released.Swap(true) {
		s.p.open.Add(-1)
	}
}

// testResolverHandler accepts every value.
type testResolverHandler struct {
	directive.ResolverHandler
}

// AddValue accepts the value.
func (testResolverHandler) AddValue(directive.Value) (uint32, bool) { return 1, true }

// RemoveValue finds no value.
func (testResolverHandler) RemoveValue(uint32) (directive.Value, bool) { return nil, false }

// ClearValues removes nothing.
func (testResolverHandler) ClearValues() []uint32 { return nil }

// TestChannelSubRestartReleasesPrevious checks that a restarted resolver keeps
// one subscription rather than one for each start.
func TestChannelSubRestartReleasesPrevious(t *testing.T) {
	// Resolve a subscription from a fake router.
	c := newTestController()
	router := &testPubSub{}
	var ps pubsub.PubSub = router
	c.pubSubCtr.SetValue(&ps)
	key, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	di := &testInstance{}
	r := &resolveBuildChannelSub{ctx: t.Context(), c: c, di: di, d: pubsub.NewBuildChannelSubscription("channel", key)}

	// Restart it, as the directive controller does.
	for range 5 {
		if err := r.Resolve(t.Context(), testResolverHandler{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := router.open.Load(); n != 1 {
		t.Errorf("the router holds %d subscriptions, want 1", n)
	}
	if n := di.disposeCbs.Load(); n != 1 {
		t.Errorf("the directive holds %d dispose callbacks, want 1", n)
	}
}

// BenchmarkDisposeDirectives measures disposing n watched directives, oldest
// first.
func BenchmarkDisposeDirectives(b *testing.B) {
	for _, n := range []int{1_000, 10_000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				// Watch the directives.
				c := newTestController()
				dis := make([]*testInstance, n)
				for i := range dis {
					dis[i] = &testInstance{}
					c.handleEstablishLink(b.Context(), dis[i])
				}

				// Dispose them from the middle out, which no list order favors.
				for i := range dis {
					di := dis[(i+n/2)%n]
					di.handler.HandleInstanceDisposed(di)
				}
			}
		})
	}
}
