package resource_provider

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/session"
)

// accountSessionWatchRetryDelay is the pause before re-watching the Session
// controller after a lookup or list error.
const accountSessionWatchRetryDelay = time.Second

// watchAccountSession closes an opened account Resource when the Session
// controller no longer lists a session for providerID and accountID.
func (r *ProviderResource) watchAccountSession(
	ctx context.Context,
	providerID string,
	accountID string,
	onSignOut func(),
) {
	// Follow the Session controller until the account signs out or ctx ends.
	for {
		signedOut, err := r.followAccountSession(ctx, providerID, accountID)
		if signedOut {
			onSignOut()
			return
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, context.Canceled) {
			continue
		}

		// Log transient lookup or list errors and retry after a short pause.
		if r.le != nil {
			r.le.WithError(err).WithField("account-id", accountID).Warn("watch account session")
		}
		select {
		case <-ctx.Done():
			return
		//gostyle:timer backoff
		case <-time.After(accountSessionWatchRetryDelay):
		}
	}
}

// followAccountSession watches the Session controller's session list and
// reports true as soon as providerID and accountID have no listed session.
func (r *ProviderResource) followAccountSession(
	ctx context.Context,
	providerID string,
	accountID string,
) (bool, error) {
	// Look up the Session controller that owns the signed-in session list.
	followCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(followCtx, r.b, "", false, cancel)
	if err != nil {
		return false, err
	}
	defer sessionCtrlRef.Release()

	// Check whether the account remains signed in after every session list change.
	bcast := sessionCtrl.GetSessionBroadcast()
	for {
		var waitCh <-chan struct{}
		bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			waitCh = getWaitCh()
		})

		entries, err := sessionCtrl.ListSessions(followCtx)
		if err != nil {
			return false, err
		}
		if followCtx.Err() != nil {
			return false, followCtx.Err()
		}
		if !hasSignedInAccountSession(entries, providerID, accountID) {
			return true, nil
		}

		select {
		case <-followCtx.Done():
			return false, followCtx.Err()
		case <-waitCh:
		}
	}
}

// hasSignedInAccountSession reports whether entries contains a session for
// providerID and accountID.
func hasSignedInAccountSession(entries []*session.SessionListEntry, providerID, accountID string) bool {
	for _, entry := range entries {
		ref := entry.GetSessionRef().GetProviderResourceRef()
		if ref.GetProviderId() == providerID && ref.GetProviderAccountId() == accountID {
			return true
		}
	}
	return false
}
