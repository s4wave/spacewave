package provider_spacewave

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/session"
)

// holdSignedInEntityKeys keeps the entity keys of every signed-in account
// unlocked until ctx ends.
//
// It holds one ref on an account's entity key store exactly while the session
// controller lists a session of that account on this provider. When the last
// such session leaves the list, it releases the ref with ReleaseAndScrub, so
// sign-out and session delete drop the keys at once instead of after the
// store's grace, unless another holder, such as a login of the same account
// still registering its session, keeps them. It is the only owner of the signed-in hold; other
// retains cover short bootstrap work.
func (p *Provider) holdSignedInEntityKeys(ctx context.Context) error {
	// Release every hold when the provider stops; the store grace scrubs.
	holds := make(map[string]*EntityKeyStoreRef)
	defer func() {
		for _, ref := range holds {
			ref.Release()
		}
	}()

	// Follow the session controller, looking it up again when it goes away.
	for {
		err := p.followSessionsForEntityKeyHolds(ctx, holds)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, context.Canceled) {
			continue
		}
		// Keep the current holds and retry after a pause.
		p.le.WithError(err).Warn("follow sessions for entity key holds")
		select {
		case <-ctx.Done():
			return nil
		//gostyle:timer backoff
		case <-time.After(entityKeyHoldRetryDelay):
		}
	}
}

// entityKeyHoldRetryDelay is the pause before following the session
// controller again after it fails.
const entityKeyHoldRetryDelay = time.Second

// followSessionsForEntityKeyHolds syncs holds with the session controller's
// list after every session change, until the controller goes away, a list
// fails, or ctx ends.
func (p *Provider) followSessionsForEntityKeyHolds(ctx context.Context, holds map[string]*EntityKeyStoreRef) error {
	// Look up the session registry, the owner of which accounts are signed in.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, p.b, "", false, cancel)
	if err != nil {
		return err
	}
	defer sessionCtrlRef.Release()

	// Resync the holds after every session change.
	bcast := sessionCtrl.GetSessionBroadcast()
	for {
		// Take the wait channel before listing so no change is missed.
		var waitCh <-chan struct{}
		bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			waitCh = getWaitCh()
		})

		entries, err := sessionCtrl.ListSessions(ctx)
		if err != nil {
			return err
		}
		p.syncEntityKeyHolds(holds, p.signedInAccountIDs(entries))

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// signedInAccountIDs returns the accounts of this provider that have a listed
// session.
func (p *Provider) signedInAccountIDs(entries []*session.SessionListEntry) map[string]struct{} {
	providerID := p.info.GetProviderId()
	ids := make(map[string]struct{})
	for _, entry := range entries {
		ref := entry.GetSessionRef().GetProviderResourceRef()
		if ref.GetProviderId() != providerID {
			continue
		}
		if accountID := ref.GetProviderAccountId(); accountID != "" {
			ids[accountID] = struct{}{}
		}
	}
	return ids
}

// syncEntityKeyHolds retains the store of each newly signed-in account and
// releases the store of each account that signed out, scrubbing it at once
// when no other holder remains.
func (p *Provider) syncEntityKeyHolds(holds map[string]*EntityKeyStoreRef, signedIn map[string]struct{}) {
	for accountID, ref := range holds {
		if _, ok := signedIn[accountID]; ok {
			continue
		}
		ref.ReleaseAndScrub()
		delete(holds, accountID)
	}
	for accountID := range signedIn {
		if _, ok := holds[accountID]; !ok {
			holds[accountID] = p.GetEntityKeyStore(accountID).Retain()
		}
	}
}
