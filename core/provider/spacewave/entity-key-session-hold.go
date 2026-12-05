package provider_spacewave

import (
	"context"

	"github.com/s4wave/spacewave/core/session"
)

// holdSignedInEntityKeys keeps the entity keys of every signed-in account
// unlocked until ctx ends.
//
// It holds one ref on an account's entity key store exactly while the session
// controller lists a session of that account on this provider. When the last
// such session leaves the list, it scrubs the store with LockAll and releases
// the ref, so sign-out and session delete drop the keys at once instead of
// after the store's grace. It is the only owner of the signed-in hold; other
// retains cover short bootstrap work.
func (p *Provider) holdSignedInEntityKeys(ctx context.Context) error {
	// Watch the session registry, the owner of which accounts are signed in.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, p.b, "", false, nil)
	if err != nil {
		return err
	}
	defer sessionCtrlRef.Release()

	// Release every hold when the provider stops; the store grace scrubs.
	holds := make(map[string]*EntityKeyStoreRef)
	defer func() {
		for _, ref := range holds {
			ref.Release()
		}
	}()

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
			if ctx.Err() != nil {
				return nil
			}
			// Keep the current holds: the next session change lists again.
			p.le.WithError(err).Warn("list sessions for entity key holds")
		} else {
			p.syncEntityKeyHolds(holds, p.signedInAccountIDs(entries))
		}

		select {
		case <-ctx.Done():
			return nil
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
// scrubs and releases the store of each account that signed out.
func (p *Provider) syncEntityKeyHolds(holds map[string]*EntityKeyStoreRef, signedIn map[string]struct{}) {
	for accountID, ref := range holds {
		if _, ok := signedIn[accountID]; ok {
			continue
		}
		p.GetEntityKeyStore(accountID).LockAll()
		ref.Release()
		delete(holds, accountID)
	}
	for accountID := range signedIn {
		if _, ok := holds[accountID]; !ok {
			holds[accountID] = p.GetEntityKeyStore(accountID).Retain()
		}
	}
}
