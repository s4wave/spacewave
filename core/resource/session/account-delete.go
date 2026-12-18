package resource_session

import (
	"context"
	"slices"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// unlinkTimeout bounds each cloud unlink after an account's volume is gone.
const unlinkTimeout = 30 * time.Second

// clearKeysTimeout bounds the key wipe after an account's sessions are gone.
const clearKeysTimeout = 30 * time.Second

// deleteProviderAccount deletes every session of a provider account and then
// the account's volume. Account delete and the source cleanup of a Merge or
// Migrate both remove an account through it.
//
// The order is the contract. No listed session may name a volume that is gone:
// the account's next mount would open an empty volume under a fresh peer key,
// and a Migrate from it would copy that key over the moved one. Nor may a
// listed session lose its keys, or it mounts under a fresh peer key and
// without its PIN lock. So the keys and the volume go only after a fresh
// session list shows none of the account's sessions, and an error or cancel
// before that check leaves both and returns, so the caller can retry.
// Removing the sessions also stops their lifetimes, which closes the volume's
// connections; the browser volume delete fails while any IndexedDB connection
// stays open. A stop between the sessions and the volume leaves an unlisted
// volume on disk, which loses nothing the person kept.
//
// Once the first session delete starts, the rest runs to its end even if ctx
// is cancelled. A failed volume delete returns an error after the cloud
// unlinks run, so the caller reports it; the volume then stays on disk
// unlisted. A failed cloud unlink is logged only, because the account is
// already gone from the session list and a retry has nothing to resume from.
//
// objectStoreID names the session object store on vol that holds the
// sessions' keys and, for a local account, their linked-cloud account ids.
func deleteProviderAccount(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	sessCtrl session.SessionController,
	providerID, accountID, objectStoreID string,
	vol volume.Volume,
) error {
	// List the account's sessions, and keep the full list to find the cloud
	// sessions to unlink after the volume is gone.
	allSessions, err := sessCtrl.ListSessions(ctx)
	if err != nil {
		return errors.Wrap(err, "list sessions")
	}
	accountSessions := filterAccountSessions(allSessions, providerID, accountID)

	// Read the linked-cloud ids, which live on the volume. This only reads, so
	// a cancel or error here leaves every session listed with its keys.
	linkedCloudIDs := readLinkedCloudIDs(ctx, le, b, objectStoreID, vol, providerID, accountSessions)

	// Delete every session, then touch the volume only once none is listed.
	// The caller may run under one of these sessions, whose stop cancels ctx,
	// so the rest of the delete ignores cancellation and runs to its end.
	ctx = context.WithoutCancel(ctx)
	for _, entry := range accountSessions {
		if err := sessCtrl.DeleteSession(ctx, entry.GetSessionRef()); err != nil {
			le.WithError(err).Warn("failed to delete session from list")
		}
	}
	remaining, err := sessCtrl.ListSessions(ctx)
	if err != nil {
		return errors.Wrap(err, "list sessions after delete")
	}
	if n := len(filterAccountSessions(remaining, providerID, accountID)); n != 0 {
		return errors.Errorf("%d sessions of the account are still listed", n)
	}

	// Wipe the unlisted sessions' keys so a volume a failed delete leaves
	// behind holds no session secrets. The volume delete below removes them
	// too, so a failure here is logged only. Removing the sessions may have
	// unloaded the account and its volume controller, so the wipe skips an
	// unserved store and runs within a deadline since ctx no longer ends.
	kctx, kcancel := context.WithTimeout(ctx, clearKeysTimeout)
	err = clearSessionKeys(kctx, b, objectStoreID, vol, accountSessions)
	kcancel()
	if err != nil {
		le.WithError(err).Warn("failed to clear session keys")
	}
	volErr := vol.Delete()

	// Unlink the cloud side's linked-local keys, each within a deadline since
	// ctx no longer ends.
	for _, cloudAccountID := range linkedCloudIDs {
		uctx, cancel := context.WithTimeout(ctx, unlinkTimeout)
		err := unlinkCloudSession(uctx, b, allSessions, cloudAccountID)
		cancel()
		if err != nil {
			le.WithError(err).WithField("cloud-account-id", cloudAccountID).
				Warn("failed to unlink cloud-side linked-local key")
		}
	}
	if volErr != nil {
		return errors.Wrap(volErr, "delete volume")
	}
	return nil
}

// filterAccountSessions returns the entries of sessions naming the account.
func filterAccountSessions(entries []*session.SessionListEntry, providerID, accountID string) []*session.SessionListEntry {
	return slices.DeleteFunc(slices.Clone(entries), func(entry *session.SessionListEntry) bool {
		ref := entry.GetSessionRef().GetProviderResourceRef()
		return ref.GetProviderId() != providerID || ref.GetProviderAccountId() != accountID
	})
}

// readLinkedCloudIDs returns the linked-cloud account ids of a local
// account's sessions. Only local sessions store one. A failed read is logged
// and returns none, which skips the cloud unlinks.
func readLinkedCloudIDs(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	objectStoreID string,
	vol volume.Volume,
	providerID string,
	sessions []*session.SessionListEntry,
) []string {
	// Only local sessions link a cloud account.
	if providerID != provider_local.ProviderID {
		return nil
	}
	var linked []string
	err := withSessionStore(ctx, b, objectStoreID, vol, false, false, func(ctx context.Context, tx kvtx.Tx) error {
		linked = nil
		for _, entry := range sessions {
			sid := entry.GetSessionRef().GetProviderResourceRef().GetId()
			data, found, err := tx.Get(ctx, provider_local.LinkedCloudKey(sid))
			if err != nil {
				return err
			}
			if found && len(data) != 0 {
				linked = append(linked, string(data))
			}
		}
		return nil
	})
	if err != nil {
		le.WithError(err).Warn("failed to read linked-cloud account ids")
		return nil
	}
	return linked
}

// clearSessionKeys deletes every key under each session's prefix in the
// session object store. Callers run it only after the sessions are unlisted:
// a listed session whose keys are gone mounts under a fresh peer key and
// without its PIN lock. It returns an error instead of waiting when no
// loaded volume controller serves the store.
func clearSessionKeys(
	ctx context.Context,
	b bus.Bus,
	objectStoreID string,
	vol volume.Volume,
	sessions []*session.SessionListEntry,
) error {
	return withSessionStore(ctx, b, objectStoreID, vol, true, true, func(ctx context.Context, tx kvtx.Tx) error {
		for _, entry := range sessions {
			prefix := []byte(entry.GetSessionRef().GetProviderResourceRef().GetId() + "/")
			err := tx.ScanPrefixKeys(ctx, prefix, func(key []byte) error {
				return tx.Delete(ctx, key)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// withSessionStore runs fn in one transaction on the session object store of
// vol, and releases the store before it returns so the volume can be deleted.
// With returnIfIdle it fails instead of waiting for a volume controller to
// serve the store.
func withSessionStore(
	ctx context.Context,
	b bus.Bus,
	objectStoreID string,
	vol volume.Volume,
	write, returnIfIdle bool,
	fn func(ctx context.Context, tx kvtx.Tx) error,
) error {
	// Open the store for this one transaction.
	handle, _, ref, err := volume.ExBuildObjectStoreAPI(ctx, b, returnIfIdle, objectStoreID, vol.GetID(), nil)
	if err != nil {
		return errors.Wrap(err, "build session object store")
	}
	if ref == nil {
		return errors.New("no loaded volume controller serves the session store")
	}
	defer ref.Release()
	objStore := handle.GetObjectStore()
	return kvtx.RunTransaction(ctx, write,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, write)
		},
		fn,
	)
}

// unlinkCloudSession deletes the linked-local key that the cloud session of
// cloudAccountID keeps for its local session. It does nothing when no listed
// cloud session names that account.
func unlinkCloudSession(ctx context.Context, b bus.Bus, sessions []*session.SessionListEntry, cloudAccountID string) error {
	// Find the cloud session that names the account.
	cloud := filterAccountSessions(sessions, provider_spacewave.ProviderID, cloudAccountID)
	if len(cloud) == 0 {
		return nil
	}

	// Open the cloud account, if a loaded provider serves it.
	acc, accRef, err := provider.ExAccessProviderAccount(ctx, b, provider_spacewave.ProviderID, cloudAccountID, true, nil)
	if err != nil {
		return errors.Wrap(err, "access cloud account")
	}
	if accRef == nil {
		return errors.New("no loaded provider serves the cloud account")
	}
	defer accRef.Release()
	swAcc, ok := acc.(*provider_spacewave.ProviderAccount)
	if !ok {
		return errors.New("cloud account is not a spacewave account")
	}

	// Delete the cloud session's linked-local key.
	return swAcc.DeleteLinkedLocalSession(ctx, cloud[0].GetSessionRef().GetProviderResourceRef().GetId())
}
