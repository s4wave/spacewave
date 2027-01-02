package session_controller

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestTransitionSessionRejectsDeletingAccounts verifies that TransitionSession
// refuses to merge when either the source or destination account is being
// deleted, matching Blood's session registry deleting-account merge guard.
func TestTransitionSessionRejectsDeletingAccounts(t *testing.T) {
	makeRef := func(account, id string) *session.SessionRef {
		return &session.SessionRef{
			ProviderResourceRef: &provider.ProviderResourceRef{
				ProviderId:        "local",
				ProviderAccountId: account,
				Id:                id,
			},
		}
	}

	t.Run("source_deleting", func(t *testing.T) {
		// Register source and destination, then mark source DELETING.
		ctx := t.Context()
		ctrl := &Controller{objStore: store_kvtx_inmem.NewStore()}
		src, dst := makeRef("acct-src", "s1"), makeRef("acct-dst", "s2")
		if _, err := ctrl.RegisterSession(ctx, src, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := ctrl.RegisterSession(ctx, dst, nil); err != nil {
			t.Fatal(err)
		}
		if err := ctrl.SetSessionState(ctx, []*session.SessionRef{src}, session.SessionListState_SESSION_LIST_STATE_DELETING); err != nil {
			t.Fatal(err)
		}

		// Transition must refuse with ErrAccountDeleting and leave dst intact.
		if err := ctrl.TransitionSession(ctx, src, dst); !errors.Is(err, session.ErrAccountDeleting) {
			t.Fatalf("TransitionSession err = %v, want ErrAccountDeleting", err)
		}
		entries, err := ctrl.ListSessions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			t.Fatalf("entries = %d, want 2 unchanged entries", len(entries))
		}
	})

	t.Run("destination_deleting", func(t *testing.T) {
		// Register source and destination, then mark destination DELETING.
		ctx := t.Context()
		ctrl := &Controller{objStore: store_kvtx_inmem.NewStore()}
		src, dst := makeRef("acct-src", "s1"), makeRef("acct-dst", "s2")
		if _, err := ctrl.RegisterSession(ctx, src, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := ctrl.RegisterSession(ctx, dst, nil); err != nil {
			t.Fatal(err)
		}
		if err := ctrl.SetSessionState(ctx, []*session.SessionRef{dst}, session.SessionListState_SESSION_LIST_STATE_DELETING); err != nil {
			t.Fatal(err)
		}

		// Transition must refuse with ErrAccountDeleting.
		if err := ctrl.TransitionSession(ctx, src, dst); !errors.Is(err, session.ErrAccountDeleting) {
			t.Fatalf("TransitionSession err = %v, want ErrAccountDeleting", err)
		}
	})
}
