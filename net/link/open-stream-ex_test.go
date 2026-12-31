//go:build !tinygo

package link_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/stream"
	stream_echo "github.com/s4wave/spacewave/net/stream/echo"
	"github.com/sirupsen/logrus"
)

// callbackCountBus counts the callbacks that callers of AddDirective hold on
// the directive instances it returns.
type callbackCountBus struct {
	bus.Bus
	// added counts every callback registered so far.
	added atomic.Int64
	// held counts the registered callbacks that were not released.
	held atomic.Int64
}

// AddDirective adds the directive and wraps its instance with the counter.
func (b *callbackCountBus) AddDirective(
	ctx context.Context,
	dir directive.Directive,
	h directive.ReferenceHandler,
) (directive.Instance, directive.Reference, error) {
	di, ref, err := b.Bus.AddDirective(ctx, dir, h)
	if err != nil {
		return nil, nil, err
	}
	return &callbackCountInstance{Instance: di, bus: b}, ref, nil
}

// callbackCountInstance reports its callbacks to a callbackCountBus.
type callbackCountInstance struct {
	directive.Instance
	// bus holds the counters.
	bus *callbackCountBus
}

// AddDisposeCallback counts the callback until its release.
func (i *callbackCountInstance) AddDisposeCallback(cb func()) func() {
	return i.bus.count(i.Instance.AddDisposeCallback(cb))
}

// AddIdleCallback counts the callback until its release.
func (i *callbackCountInstance) AddIdleCallback(cb directive.IdleCallback) func() {
	return i.bus.count(i.Instance.AddIdleCallback(cb))
}

// count adds one held callback and returns rel wrapped to subtract it once.
func (b *callbackCountBus) count(rel func()) func() {
	// Count the registration.
	b.added.Add(1)
	b.held.Add(1)

	// Subtract it on the first release only.
	var released atomic.Bool
	return func() {
		if !released.Swap(true) {
			b.held.Add(-1)
		}
		rel()
	}
}

// openStreamFixture is a bus with one stub link to a peer whose demand another
// holder shares, so the demand outlives each stream the test opens.
type openStreamFixture struct {
	// bus counts the callbacks of each stream open.
	bus *callbackCountBus
	// demand is the EstablishLinkWithPeer directive the streams share.
	demand directive.Instance
}

// newOpenStreamFixture serves lnk to the peer and holds the demand for it.
func newOpenStreamFixture(t *testing.T, lnk link.MountedLink) *openStreamFixture {
	t.Helper()

	// Serve the link on a bus with no other controllers.
	b, _, err := cbc.NewCoreBus(t.Context(), logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	rel, err := b.AddHandler(directive.NewFuncHandler(
		func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
			if _, ok := di.GetDirective().(link.EstablishLinkWithPeer); !ok {
				return nil, nil
			}
			return directive.R(directive.NewValueResolver([]link.MountedLink{lnk}), nil)
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rel)

	// Hold the demand for the whole test.
	demand, ref, err := b.AddDirective(t.Context(), link.NewEstablishLinkWithPeer("local", "remote"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	return &openStreamFixture{bus: &callbackCountBus{Bus: b}, demand: demand}
}

// open opens a stream to the peer.
func (f *openStreamFixture) open(t *testing.T) (link.MountedStream, func(), error) {
	t.Helper()
	return link.OpenStreamWithPeerEx(
		t.Context(), f.bus, stream_echo.DefaultProtocolID, "local", "remote", 0, stream.OpenOpts{},
	)
}

// checkCallbacks fails the test unless an open watched the demand and no open
// holds a callback on it anymore.
func (f *openStreamFixture) checkCallbacks(t *testing.T) {
	t.Helper()
	if f.bus.added.Load() == 0 {
		t.Fatal("the open registered no callback to count")
	}
	if held := f.bus.held.Load(); held != 0 {
		t.Fatalf("callbacks held on the demand = %d, want 0", held)
	}
}

// checkRefs fails the test unless the demand has want references.
func (f *openStreamFixture) checkRefs(t *testing.T, want int) {
	t.Helper()
	if got := len(f.demand.GetReferences()); got != want {
		t.Fatalf("references to the demand = %d, want %d", got, want)
	}
}

// TestOpenStreamWithPeerExHoldsOnlyDemand checks that an open stream leaves no
// callback on the shared demand, yet holds the demand until its release.
func TestOpenStreamWithPeerExHoldsOnlyDemand(t *testing.T) {
	// Open two streams beside the fixture's own reference.
	f := newOpenStreamFixture(t, &stubLink{uuid: 1, path: link.PathLAN})
	_, releaseFirst, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFirst()
	_, releaseSecond, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSecond()

	// Both streams hold the demand, and neither still watches it.
	f.checkCallbacks(t)
	f.checkRefs(t, 3)

	// A repeated release gives up only the stream's own reference.
	releaseFirst()
	releaseFirst()
	f.checkRefs(t, 2)
	releaseSecond()
	f.checkRefs(t, 1)
}

// TestOpenStreamWithPeerExFailedOpenLeavesNothing checks that an open the link
// refuses keeps neither a callback nor a reference on the shared demand.
func TestOpenStreamWithPeerExFailedOpenLeavesNothing(t *testing.T) {
	// Refuse the open with an error that ends it.
	f := newOpenStreamFixture(t, &stubLink{uuid: 1, path: link.PathLAN, openErr: context.DeadlineExceeded})
	_, release, err := f.open(t)
	if err != context.DeadlineExceeded {
		t.Fatalf("open error = %v, want %v", err, context.DeadlineExceeded)
	}

	// Only the fixture's reference remains, and the release does nothing.
	f.checkCallbacks(t)
	f.checkRefs(t, 1)
	release()
	f.checkRefs(t, 1)
}

// TestOpenStreamWithPeerExDemandEndsFirst checks that a demand that ends under
// an open stream leaves the stream on its link and its release harmless.
func TestOpenStreamWithPeerExDemandEndsFirst(t *testing.T) {
	// Open a stream and end the demand while the stream holds it.
	lnk := &stubLink{uuid: 1, path: link.PathLAN}
	f := newOpenStreamFixture(t, lnk)
	ms, release, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	f.demand.Close()

	// The stream keeps its link, and releasing it twice is safe.
	if got := ms.GetLink(); got != link.MountedLink(lnk) {
		t.Fatalf("stream link = %v, want the opened link", got)
	}
	release()
	release()
	f.checkCallbacks(t)

	// A later open demands the peer again.
	_, releaseNext, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	releaseNext()
}
