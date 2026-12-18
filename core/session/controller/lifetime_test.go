package session_controller

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestDeleteSessionStopsMountedLifetime checks that deletion commits before
// cleanup, permits cleanup to call the controller, and forgets completed mounts.
func TestDeleteSessionStopsMountedLifetime(t *testing.T) {
	// Register the Session in the production controller's in-memory store.
	ctx := t.Context()
	controller := &Controller{objStore: store_kvtx_inmem.NewStore()}
	ref := &session.SessionRef{ProviderResourceRef: &provider.ProviderResourceRef{
		Id: "session", ProviderId: "spacewave", ProviderAccountId: "account",
	}}
	entry, err := controller.RegisterSession(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Bind provider cleanup that reenters the registry after deletion has committed.
	stopped := false
	var release func()
	release = controller.TrackSession(ref, func(ctx context.Context) error {
		// Verify that logout committed its registry change before invoking cleanup.
		stored, err := controller.GetSessionByIdx(ctx, entry.GetSessionIndex())
		if err != nil {
			return err
		}
		if stored != nil {
			t.Fatal("provider cleanup ran before the Session registration was deleted")
		}

		// Release the provider's retained lifetime through the controller API.
		stopped = true
		release()
		return nil
	})

	// Delete through the public operation and require cleanup before it returns.
	if err := controller.DeleteSession(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if !stopped {
		t.Fatal("DeleteSession returned without stopping the mounted Session")
	}

	// Replaying logout must not invoke a lifetime that has already released.
	stopped = false
	if err := controller.DeleteSession(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if stopped {
		t.Fatal("DeleteSession stopped an already released lifetime")
	}
}

// TestSetSessionStateStopsLifetimes checks that marking a Session DELETING
// stores the state and stops its mounted lifetime, and that a lifetime the
// mount registers only after the mark is stopped at once.
func TestSetSessionStateStopsLifetimes(t *testing.T) {
	// Register the Session and track one mount of it.
	ctx := t.Context()
	controller := &Controller{objStore: store_kvtx_inmem.NewStore()}
	ref := &session.SessionRef{ProviderResourceRef: &provider.ProviderResourceRef{
		Id: "session", ProviderId: "spacewave", ProviderAccountId: "account",
	}}
	entry, err := controller.RegisterSession(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	early := make(chan struct{})
	releaseEarly := controller.TrackSession(ref, func(context.Context) error {
		close(early)
		return nil
	})
	defer releaseEarly()

	// Mark it DELETING: the state is stored and the mount stops.
	deleting := session.SessionListState_SESSION_LIST_STATE_DELETING
	if err := controller.SetSessionState(ctx, []*session.SessionRef{ref}, deleting); err != nil {
		t.Fatal(err)
	}
	stored, err := controller.GetSessionByIdx(ctx, entry.GetSessionIndex())
	if err != nil {
		t.Fatal(err)
	}
	if stored.GetState() != deleting {
		t.Fatalf("stored state %v, want DELETING", stored.GetState())
	}
	select {
	case <-early:
	default:
		t.Fatal("SetSessionState returned without stopping the mounted Session")
	}

	// A mount that registers after the mark is stopped at once.
	late := make(chan struct{})
	releaseLate := controller.TrackSession(ref.CloneVT(), func(context.Context) error {
		close(late)
		return nil
	})
	defer releaseLate()
	select {
	case <-late:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(5 * time.Second):
		t.Fatal("a lifetime registered after the mark kept running")
	}
}
