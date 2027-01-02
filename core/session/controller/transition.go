package session_controller

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/db/kvtx"
)

// TransitionSession replaces an attachment at its existing index after the
// destination has durably accepted its credential. Source credentials remain
// in their provider volume for recovery. Replaying the same transition is safe.
func (c *Controller) TransitionSession(ctx context.Context, source, destination *session.SessionRef) error {
	// Validate both Session references before replacing an attachment.
	if err := source.Validate(); err != nil {
		return err
	}
	if err := destination.Validate(); err != nil {
		return err
	}
	if source.EqualVT(destination) {
		return nil
	}

	// Serialize registry writes and open the object store for the transition.
	c.writeMtx.Lock()
	defer c.writeMtx.Unlock()
	store, err := c.getObjectStore(ctx)
	if err != nil {
		return err
	}

	// Replace the Session attachment and provider metadata in one transaction.
	err = kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
		return store.NewTransaction(ctx, true)
	}, func(ctx context.Context, tx kvtx.Tx) error {
		// Locate the source and any existing destination Session registration,
		// and check whether either account is being deleted.
		var old, next *session.SessionListEntry
		var accountDeleting bool
		srcProv := source.GetProviderResourceRef()
		dstProv := destination.GetProviderResourceRef()
		if err := tx.ScanPrefix(ctx, sessionListPrefix, func(_ []byte, data []byte) error {
			// Decode each Session registration and match the transition references.
			entry := &session.SessionListEntry{}
			if err := entry.UnmarshalVT(data); err != nil {
				return err
			}
			entryProv := entry.GetSessionRef().GetProviderResourceRef()
			if entry.GetState() != session.SessionListState_SESSION_LIST_STATE_ACTIVE &&
				((entryProv.GetProviderId() == srcProv.GetProviderId() && entryProv.GetProviderAccountId() == srcProv.GetProviderAccountId()) ||
					(entryProv.GetProviderId() == dstProv.GetProviderId() && entryProv.GetProviderAccountId() == dstProv.GetProviderAccountId())) {
				accountDeleting = true
			}
			if entry.GetSessionRef().EqualVT(source) {
				old = entry
			}
			if entry.GetSessionRef().EqualVT(destination) {
				next = entry
			}
			return nil
		}); err != nil {
			return err
		}

		// Refuse a transition when either account is being deleted, because
		// keeping the source entry's state would carry deletion onto destination.
		if accountDeleting {
			return session.ErrAccountDeleting
		}

		// Treat an already completed transition as success and reject a missing source.
		if old == nil {
			if next != nil {
				return nil
			}
			return errors.New("the source Session is no longer registered")
		}

		// Store the destination reference at the source Session index.
		old.SessionRef = destination.CloneVT()
		data, err := old.MarshalVT()
		if err != nil {
			return err
		}
		if err := tx.Set(ctx, sessionListEntryKey(old.GetSessionIndex()), data); err != nil {
			return err
		}

		// Read the source Session metadata so its display name and creation time survive.
		data, found, err := tx.Get(ctx, sessionMetaKey(old.GetSessionIndex()))
		if err != nil {
			return err
		}
		metadata := &session.SessionMetadata{}
		if found {
			if err := metadata.UnmarshalVT(data); err != nil {
				return err
			}
		}

		// Resolve the destination provider identity and display name.
		ref := destination.GetProviderResourceRef()
		metadata.ProviderId = ref.GetProviderId()
		metadata.ProviderAccountId = ref.GetProviderAccountId()
		displayName, err := transitionProviderDisplayName(ctx, tx, next, ref.GetProviderId())
		if err != nil {
			return err
		}

		// Store the destination provider metadata at the retained Session index.
		metadata.ProviderDisplayName = displayName
		data, err = metadata.MarshalVT()
		if err != nil {
			return err
		}
		if err := tx.Set(ctx, sessionMetaKey(old.GetSessionIndex()), data); err != nil {
			return err
		}

		// Remove any duplicate destination Session registration and metadata.
		if next != nil && next.GetSessionIndex() != old.GetSessionIndex() {
			if err := tx.Delete(ctx, sessionListEntryKey(next.GetSessionIndex())); err != nil {
				return err
			}
			return tx.Delete(ctx, sessionMetaKey(next.GetSessionIndex()))
		}
		return nil
	})

	// Notify Session observers only after the transition commits.
	if err == nil {
		c.notifySessionsChanged()
	}
	return err
}

// transitionProviderDisplayName returns the destination provider's label,
// preferring the label its provider registered for the destination Session.
func transitionProviderDisplayName(ctx context.Context, tx kvtx.Tx, next *session.SessionListEntry, providerID string) (string, error) {
	if next != nil {
		data, found, err := tx.Get(ctx, sessionMetaKey(next.GetSessionIndex()))
		if err != nil {
			return "", err
		}
		if found {
			metadata := &session.SessionMetadata{}
			if err := metadata.UnmarshalVT(data); err != nil {
				return "", err
			}
			if name := metadata.GetProviderDisplayName(); name != "" {
				return name, nil
			}
		}
	}
	if providerID == "local" {
		return "Local", nil
	}
	return "Cloud", nil
}
