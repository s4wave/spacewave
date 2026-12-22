package transport_slot

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/util/backoff"
	"github.com/sirupsen/logrus"
)

// testTransport is a transport the test makes ready, fails and closes.
type testTransport struct {
	// ready is closed once the transport is ready.
	ready chan struct{}
	// failed carries the error that ends the transport.
	failed chan error
	// stuck keeps the transport open after its cancellation until closed.
	stuck chan struct{}
	// running counts the transports of the test that run now.
	running *int
	// err is the failure Err returns.
	err error
}

// Execute runs until ctx ends or the test fails the transport.
func (s *testTransport) Execute(ctx context.Context) error {
	// Count the transport while it runs.
	*s.running++
	defer func() { *s.running-- }()

	// Run until the end, then close when the test lets it.
	select {
	case <-ctx.Done():
	case s.err = <-s.failed:
		return nil
	}
	if s.stuck != nil {
		<-s.stuck
	}
	return context.Canceled
}

// AwaitReady waits for the test to make the transport ready or fail it.
func (s *testTransport) AwaitReady(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ready:
		return nil
	case err := <-s.failed:
		return err
	}
}

// Err returns the failure.
func (s *testTransport) Err() error { return s.err }

// slotTest drives one slot.
type slotTest struct {
	*Slot[*testTransport, string]
	t *testing.T
	// built holds every transport the slot started, in order.
	built []*testTransport
	// running counts the transports that run now.
	running int
	// changes counts the calls of the slot's changed function.
	changes int
}

// result is what one Ensure returned.
type result struct {
	st      *testTransport
	started bool
	err     error
}

// newSlotTest builds an empty slot.
func newSlotTest(t *testing.T) *slotTest {
	h := &slotTest{t: t}
	h.Slot = New[*testTransport, string](logrus.NewEntry(logrus.New()), &backoff.Backoff{}, func() { h.changes++ })
	return h
}

// ensure calls Ensure in the background until it waits or returns.
func (h *slotTest) ensure(ctx context.Context, config string, policy Policy) <-chan result {
	out := make(chan result, 1)
	go func() {
		st, started, err := h.Ensure(ctx, h.t.Context(), config, policy, func() (*testTransport, error) {
			if h.running != 0 {
				h.t.Error("a transport started beside another one")
			}
			st := &testTransport{ready: make(chan struct{}), failed: make(chan error, 1), running: &h.running}
			h.built = append(h.built, st)
			return st, nil
		})
		out <- result{st, started, err}
	}()
	synctest.Wait()
	return out
}

// require checks what an Ensure returned.
func (h *slotTest) require(out <-chan result, st *testTransport, started bool, want error) {
	h.t.Helper()
	synctest.Wait()
	select {
	case got := <-out:
		if got.st != st || got.started != started || !errors.Is(got.err, want) {
			h.t.Fatalf("Ensure = %p, %v, %v, want %p, %v, %v", got.st, got.started, got.err, st, started, want)
		}
	default:
		h.t.Fatal("Ensure did not return")
	}
}

// TestEnsureSharesOneStart proves callers that can use one transport wait for
// the same start, and that later callers get it at once.
func TestEnsureSharesOneStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSlotTest(t)
		first := h.ensure(t.Context(), "a", PolicyMatch)
		same := h.ensure(t.Context(), "a", PolicyMatch)
		follow := h.ensure(t.Context(), "b", PolicyFollow)
		close(h.built[0].ready)
		h.require(first, h.built[0], true, nil)
		h.require(same, h.built[0], false, nil)
		h.require(follow, h.built[0], false, nil)
		h.require(h.ensure(t.Context(), "a", PolicyMatch), h.built[0], false, nil)
		if h.Get() != h.built[0] || len(h.built) != 1 {
			t.Fatalf("built %d transports, want 1", len(h.built))
		}
	})
}

// TestReplacementSupersedesWaiters proves a replacement ends the wait of the
// caller it displaced and carries the one that follows any transport along.
func TestReplacementSupersedesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Displace a transport that is still starting.
		h := newSlotTest(t)
		first := h.ensure(t.Context(), "a", PolicyMatch)
		same := h.ensure(t.Context(), "a", PolicyMatch)
		follow := h.ensure(t.Context(), "c", PolicyFollow)
		second := h.ensure(t.Context(), "b", PolicyMatch)
		h.require(first, nil, true, ErrSuperseded)
		h.require(same, nil, false, ErrSuperseded)
		close(h.built[1].ready)
		h.require(second, h.built[1], true, nil)
		h.require(follow, h.built[1], false, nil)

		// Carry along a follower whose own start was displaced.
		if err := h.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		follow = h.ensure(t.Context(), "a", PolicyFollow)
		second = h.ensure(t.Context(), "b", PolicyMatch)
		close(h.built[3].ready)
		h.require(second, h.built[3], true, nil)
		h.require(follow, h.built[3], false, nil)

		// Replace a ready one, even with its own configuration.
		third := h.ensure(t.Context(), "b", PolicyReplace)
		close(h.built[4].ready)
		h.require(third, h.built[4], true, nil)
	})
}

// TestGivingUpStopsOnlyTheStartedTransport proves a caller that gives up stops
// what it started, and a follower then starts its own.
func TestGivingUpStopsOnlyTheStartedTransport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Give up while another caller follows the start.
		h := newSlotTest(t)
		ctx, cancel := context.WithCancel(t.Context())
		first := h.ensure(ctx, "a", PolicyMatch)
		follow := h.ensure(t.Context(), "b", PolicyFollow)
		cancel()
		h.require(first, nil, true, context.Canceled)
		close(h.built[1].ready)
		h.require(follow, h.built[1], true, nil)

		// Give up on following a start, which goes on.
		replaced := h.ensure(t.Context(), "c", PolicyMatch)
		ctx, cancel = context.WithCancel(t.Context())
		second := h.ensure(ctx, "c", PolicyMatch)
		cancel()
		h.require(second, nil, false, context.Canceled)
		close(h.built[2].ready)
		h.require(replaced, h.built[2], true, nil)
	})
}

// TestOwnerEndIsNotAFailedStart proves a follower does not fail when the
// transport it followed ended with the caller that owned it.
func TestOwnerEndIsNotAFailedStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start a transport owned by a caller that then ends.
		h := newSlotTest(t)
		ctx, cancel := context.WithCancel(t.Context())
		first := make(chan error, 1)
		go func() {
			_, _, err := h.Ensure(ctx, ctx, "a", PolicyMatch, func() (*testTransport, error) {
				return &testTransport{ready: make(chan struct{}), failed: make(chan error, 1), running: &h.running}, nil
			})
			first <- err
		}()
		synctest.Wait()
		follow := h.ensure(t.Context(), "a", PolicyMatch)
		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("first = %v, want canceled", err)
		}
		synctest.Wait()
		close(h.built[0].ready)
		h.require(follow, h.built[0], true, nil)
	})
}

// TestFailedStartEmptiesTheSlot proves a transport that cannot start reports
// why and leaves nothing behind.
func TestFailedStartEmptiesTheSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSlotTest(t)
		refused := errors.New("refused")
		first := h.ensure(t.Context(), "a", PolicyMatch)
		follow := h.ensure(t.Context(), "a", PolicyMatch)
		h.finishStart(h.current(), refused, false)
		h.require(first, nil, true, refused)
		h.require(follow, nil, false, refused)
		if h.Get() != nil || h.current() != nil || h.running != 0 {
			t.Fatal("the failed transport still holds the slot")
		}
	})
}

// TestReadyTransportEndEmptiesTheSlot proves the end of a ready transport is
// announced to a watcher and to the slot's owner.
func TestReadyTransportEndEmptiesTheSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start a transport, then end it.
		h := newSlotTest(t)
		out := h.ensure(t.Context(), "a", PolicyMatch)
		close(h.built[0].ready)
		h.require(out, h.built[0], true, nil)
		st, wait := h.GetWithWait()
		changes := h.changes
		st.failed <- errors.New("credential rejected")
		<-wait
		synctest.Wait()
		if h.Get() != nil || h.changes != changes+1 {
			t.Fatalf("the ended transport still shows, or %d changes, want %d", h.changes, changes+1)
		}
	})
}

// TestStopKeepsSlotUntilClosed proves nothing starts beside a transport that
// does not close, and that a caller that gave up still stops one.
func TestStopKeepsSlotUntilClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Hold the transport open past its cancellation.
		h := newSlotTest(t)
		out := h.ensure(t.Context(), "a", PolicyMatch)
		h.built[0].stuck = make(chan struct{})
		close(h.built[0].ready)
		h.require(out, h.built[0], true, nil)

		// Refuse a replacement that cannot wait for it.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, _, err := h.Ensure(ctx, t.Context(), "b", PolicyMatch, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Ensure = %v, want the caller's deadline", err)
		}
		if h.current() == nil || h.Get() != nil {
			t.Fatal("a closing transport must keep the slot and stay hidden")
		}

		// Let it close, and stop on a context that already ended.
		close(h.built[0].stuck)
		synctest.Wait()
		if err := h.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if h.current() != nil {
			t.Fatal("the closed transport still holds the slot")
		}
	})
}

// TestStopIfMatchesConfiguration proves a selective stop leaves other
// transports running and ends the starter's wait.
func TestStopIfMatchesConfiguration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSlotTest(t)
		out := h.ensure(t.Context(), "a", PolicyMatch)
		if err := h.StopIf(t.Context(), func(c string) bool { return c == "b" }); err != nil || h.Get() == nil {
			t.Fatalf("StopIf stopped another configuration, or failed: %v", err)
		}
		if err := h.StopIf(t.Context(), func(c string) bool { return c == "a" }); err != nil || h.Get() != nil {
			t.Fatalf("StopIf did not stop its configuration: %v", err)
		}
		h.require(out, nil, true, ErrStopped)
	})
}
