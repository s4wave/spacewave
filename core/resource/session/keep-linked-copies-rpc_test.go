package resource_session_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// keepLinkedCopiesStream collects the values a WatchKeepLinkedCopies call
// sends.
type keepLinkedCopiesStream struct {
	srpc.Stream
	ctx  context.Context
	msgs chan *s4wave_session.WatchKeepLinkedCopiesResponse
}

// Context returns the stream context.
func (m *keepLinkedCopiesStream) Context() context.Context {
	return m.ctx
}

// Send collects one watched value.
func (m *keepLinkedCopiesStream) Send(resp *s4wave_session.WatchKeepLinkedCopiesResponse) error {
	select {
	case m.msgs <- resp:
		return nil
	case <-m.ctx.Done():
		return m.ctx.Err()
	}
}

// SendAndClose collects the last watched value.
func (m *keepLinkedCopiesStream) SendAndClose(resp *s4wave_session.WatchKeepLinkedCopiesResponse) error {
	return m.Send(resp)
}

// TestKeepLinkedCopiesRPC checks that one session resource's
// WatchKeepLinkedCopies follows the setting another resource of the same
// session stores with SetKeepLinkedCopies.
func TestKeepLinkedCopiesRPC(t *testing.T) {
	// Start a local session with two resources, as two windows of the app.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	watcher := env.buildSessionResource(ctx, t, sessRef)
	writer := env.buildSessionResource(ctx, t, sessRef)

	// Watch the setting through the first resource.
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	strm := &keepLinkedCopiesStream{ctx: wctx, msgs: make(chan *s4wave_session.WatchKeepLinkedCopiesResponse, 4)}
	done := make(chan error, 1)
	go func() {
		done <- watcher.WatchKeepLinkedCopies(&s4wave_session.WatchKeepLinkedCopiesRequest{}, strm)
	}()
	next := func(want bool, atLeast uint64) {
		t.Helper()
		select {
		case got := <-strm.msgs:
			if got.GetKeep() != want || got.GetRevision() < atLeast {
				t.Fatalf("watch sent %v, want keep=%v at revision >= %d", got, want, atLeast)
			}
		case err := <-done:
			t.Fatalf("watch ended: %v", err)
		case <-ctx.Done():
			t.Fatalf("watch sent nothing, want keep=%v", want)
		}
	}

	// A new account keeps no full copy.
	next(false, 0)

	// Each write through the second resource reaches the watch.
	for _, keep := range []bool{true, false} {
		resp, err := writer.SetKeepLinkedCopies(ctx, &s4wave_session.SetKeepLinkedCopiesRequest{Keep: keep})
		if err != nil {
			t.Fatal(err)
		}
		next(keep, resp.GetRevision())
	}

	// Cancelling the stream ends the watch.
	wcancel()
	if err := <-done; err == nil {
		t.Fatal("watch ended without the cancellation error")
	}
}
