package resource_session

import (
	"context"
	"os"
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

// legacyDelete selects deleteProviderAccountLegacy, the order before the
// session list states, as a switch back while the new delete has not yet run
// in production: SPACEWAVE_ACCOUNT_DELETE=legacy in the process environment
// of a native build, or in a browser build's globalThis.BLDR_RUNTIME_WASM_ENV,
// which the document merges into the runtime's environment before Go starts.
// It is read once, at startup.
var legacyDelete = os.Getenv("SPACEWAVE_ACCOUNT_DELETE") == "legacy"

// unlinkTimeout bounds each cloud unlink after an account's volume is gone.
const unlinkTimeout = 30 * time.Second

// deleteVolumeTimeout bounds how long a delete waits for the plugin host, which
// itself waits at most 30 seconds for the volume to close.
const deleteVolumeTimeout = time.Minute

// clearKeysTimeout bounds the key wipe after an account's sessions are gone.
const clearKeysTimeout = 30 * time.Second

// deleteProviderAccount deletes a provider account: its volume and every
// entry of it in the session list. Account delete and the source cleanup of
// a Merge or Migrate both remove an account through it, after their own
// checks have passed.
//
// The session list is the durable record of a delete in progress. In order:
//
//  1. Every listed entry of the account turns DELETING, which stops its
//     lifetimes and so closes the volume's connections; IndexedDB's
//     deleteDatabase blocks while any stay open. The state is final: a
//     DELETING entry never opens again, and the next mount of the account or
//     the next startup resumes the delete (ResumeAccountDelete).
//  2. A fresh list must show every entry of the account DELETING.
//  3. The session keys go, best effort, so a volume whose delete fails holds
//     no session secrets.
//  4. The volume goes. When the plugin host owns its file, step 5 comes first
//     and closes the volume, and the host then deletes it.
//  5. The account's tracker, if it has a reference, refuses for good.
//  6. Each cloud session's link to one of the account's indexes goes.
//  7. The entries go, last, so a stop anywhere before leaves a DELETING entry
//     for the resume to find.
//
// Invariant: a volume the delete removed is never created again, since no
// opener takes a new reference to an account with a DELETING entry
// (session.CheckAccountOpenable), a tracker that ran through the delete
// records a refusal before the entries go and never reopens the volume
// (session.RefuseDeletingTracker), and the resume deletes the volume through
// its storage without opening it; and no ACTIVE entry names a volume that is
// gone, since step 4 follows step 2.
//
// Once step 1 starts the rest ignores ctx's cancellation, since the caller
// may run under one of the stopped sessions. A failure up to step 5 is
// returned with the entries DELETING, for the resume. A failure in steps 6
// or 7 is only logged: the account is gone, and the resume finishes them.
//
// objectStoreID names the session object store on vol that holds the
// sessions' keys.
func deleteProviderAccount(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	sessCtrl session.SessionController,
	providerID, accountID, objectStoreID string,
	vol volume.Volume,
) error {
	// Run the legacy delete when selected.
	if legacyDelete {
		return deleteProviderAccountLegacy(ctx, le, b, sessCtrl, providerID, accountID, objectStoreID, vol)
	}

	// Serialize with a resume of the same account in this process.
	release, err := lockAccountDeletes(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Turn the account's entries DELETING, which stops their lifetimes.
	ctx = context.WithoutCancel(ctx)
	account, err := markAccountDeleting(ctx, le, sessCtrl, providerID, accountID)
	if err != nil {
		return err
	}

	// Wipe the keys, best effort: the volume delete removes them too. The
	// stopped sessions may have unloaded the volume controller, so the wipe
	// skips an unserved store and runs within a deadline.
	kctx, kcancel := context.WithTimeout(ctx, clearKeysTimeout)
	err = clearSessionKeys(kctx, b, objectStoreID, vol, account)
	kcancel()
	if err != nil {
		le.WithError(err).Warn("failed to clear session keys")
	}

	// Delete the volume; on a failure the entries stay DELETING.
	if err := deleteOpenVolume(ctx, b, providerID, accountID, vol); err != nil {
		return errors.Wrap(err, "delete volume")
	}

	// Make the account's tracker refuse for good while the entries are
	// DELETING, so one that ran through the delete cannot create the volume
	// again on a later rerun.
	if err := refuseDeletingAccount(ctx, b, providerID, accountID); err != nil {
		return errors.Wrap(err, "account volume deleted; look up its provider")
	}

	// Past the volume delete the account is gone; what remains falls to the
	// resume when it fails here.
	if err := finishAccountDelete(ctx, le, b, sessCtrl, providerID, accountID); err != nil {
		le.WithError(err).Warn("account volume deleted; the next startup finishes its entries")
	}
	return nil
}

// markAccountDeleting turns every listed entry of the account DELETING and
// returns the entries once a fresh list shows each of them DELETING. A
// session registered for the account between the two lists fails the check;
// its entry stays ACTIVE and the caller returns before the volume goes.
func markAccountDeleting(
	ctx context.Context,
	le *logrus.Entry,
	sessCtrl session.SessionController,
	providerID, accountID string,
) ([]*session.SessionListEntry, error) {
	// Write the state. An error after the write, from a lifetime that failed
	// to stop, is logged; the check below decides.
	entries, err := sessCtrl.ListSessions(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list sessions")
	}
	refs := sessionRefs(filterAccountSessions(entries, providerID, accountID))
	if err := sessCtrl.SetSessionState(ctx, refs, session.SessionListState_SESSION_LIST_STATE_DELETING); err != nil {
		le.WithError(err).Warn("failed to mark the sessions deleting")
	}

	// Require every entry of the account DELETING before the volume goes.
	entries, err = sessCtrl.ListSessions(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list sessions after the mark")
	}
	account := filterAccountSessions(entries, providerID, accountID)
	for _, entry := range account {
		if entry.GetState() != session.SessionListState_SESSION_LIST_STATE_DELETING {
			return nil, errors.Errorf("session %d of the account is not deleting", entry.GetSessionIndex())
		}
	}
	return account, nil
}

// finishAccountDelete unlinks every cloud session from the account's indexes
// and then removes the account's entries; the account's volume must be gone.
// An unlink that fails keeps the entries, whose indexes the link names, so a
// later session cannot take an index a cloud session still links.
func finishAccountDelete(ctx context.Context, le *logrus.Entry, b bus.Bus, sessCtrl session.SessionController, providerID, accountID string) error {
	// Unlink the cloud sessions that name one of a local account's indexes.
	// The session list gives a new session the index after the highest, so
	// removing these entries with a link left behind could let a later
	// account take an index the link names; a resume retries instead.
	entries, err := sessCtrl.ListSessions(ctx)
	if err != nil {
		return errors.Wrap(err, "list sessions before the unlinks")
	}
	account := filterAccountSessions(entries, providerID, accountID)
	if providerID == provider_local.ProviderID {
		if err := unlinkCloudSessions(ctx, le, b, entries, account); err != nil {
			return errors.Wrap(err, "unlink cloud sessions")
		}
	}

	// Remove the entries.
	for _, entry := range account {
		if err := sessCtrl.DeleteSession(ctx, entry.GetSessionRef()); err != nil {
			return errors.Wrap(err, "remove a session of the deleted account")
		}
	}
	return nil
}

// sessionRefs returns the refs of entries.
func sessionRefs(entries []*session.SessionListEntry) []*session.SessionRef {
	refs := make([]*session.SessionRef, 0, len(entries))
	for _, entry := range entries {
		refs = append(refs, entry.GetSessionRef())
	}
	return refs
}

// accountDeleteSem serializes the account deletes and resumes this process
// runs, so a resume never deletes a volume an in-process delete holds open.
// Deletes are rare and short, so one slot for every account suffices.
var accountDeleteSem = make(chan struct{}, 1)

// lockAccountDeletes takes accountDeleteSem until ctx ends and returns its
// release.
func lockAccountDeletes(ctx context.Context) (func(), error) {
	select {
	case accountDeleteSem <- struct{}{}:
		return func() { <-accountDeleteSem }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// deleteProviderAccountLegacy is the delete legacyDelete selects, the order
// before the session list states: it removes the account's sessions, checks
// a fresh list shows none, wipes their keys, deletes the volume, and unlinks
// the cloud sessions. A stop between the sessions and the volume leaves the
// volume on disk unlisted, and nothing resumes it.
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
func deleteProviderAccountLegacy(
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
	if errors.Is(volErr, volume.ErrDeleteThroughStorage) {
		// The legacy delete leaves a volume that the plugin host owns on disk,
		// as it always has.
		le.WithError(volErr).Warn("left the account's volume on disk")
		volErr = nil
	}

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

// unlinkCloudSessions deletes the linked-local key of each listed ACTIVE
// cloud session whose key names the index of one of deleted. A key naming
// another local session, such as one the cloud account was linked to since,
// stays. It logs each cloud account's failure, goes on to the next, and
// returns the last failure.
func unlinkCloudSessions(ctx context.Context, le *logrus.Entry, b bus.Bus, sessions, deleted []*session.SessionListEntry) error {
	// Collect the deleted indexes and the cloud accounts to open. A cloud
	// account under its own delete is skipped: its links go with its volume.
	gone := make(map[uint32]struct{}, len(deleted))
	for _, e := range deleted {
		gone[e.GetSessionIndex()] = struct{}{}
	}
	cloud := make(map[string][]*session.SessionListEntry)
	for _, e := range sessions {
		provRef := e.GetSessionRef().GetProviderResourceRef()
		if provRef.GetProviderId() == provider_spacewave.ProviderID &&
			e.GetState() == session.SessionListState_SESSION_LIST_STATE_ACTIVE {
			cloud[provRef.GetProviderAccountId()] = append(cloud[provRef.GetProviderAccountId()], e)
		}
	}

	// Unlink each cloud account's sessions within a deadline.
	var failed error
	for cloudAccountID, entries := range cloud {
		uctx, cancel := context.WithTimeout(ctx, unlinkTimeout)
		err := unlinkCloudAccount(uctx, b, cloudAccountID, entries, gone)
		cancel()
		if err != nil {
			le.WithError(err).WithField("cloud-account-id", cloudAccountID).Warn("failed to unlink cloud-side linked-local key")
			failed = err
		}
	}
	return failed
}

// unlinkCloudAccount deletes the linked-local key of each of the cloud
// account's sessions in entries whose key names an index in gone.
func unlinkCloudAccount(ctx context.Context, b bus.Bus, cloudAccountID string, entries []*session.SessionListEntry, gone map[uint32]struct{}) error {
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

	// Delete each key that names a deleted index.
	for _, entry := range entries {
		sid := entry.GetSessionRef().GetProviderResourceRef().GetId()
		found, idx, err := swAcc.GetLinkedLocalSession(ctx, sid)
		if err != nil {
			return err
		}
		if _, ok := gone[idx]; !found || !ok {
			continue
		}
		if err := swAcc.DeleteLinkedLocalSession(ctx, sid); err != nil {
			return err
		}
	}
	return nil
}

// unlinkCloudSession is the legacy delete's unlink. It deletes the
// linked-local key that the cloud session of cloudAccountID keeps for its
// local session. It does nothing when no listed cloud session names that
// account.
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

// deleteOpenVolume deletes the account's volume, which vol still has open, while
// the account's entries are DELETING. On a native device the plugin host owns
// the file, so the account's tracker refuses for good first, which closes vol,
// and the volume then goes through its storage, as a resume deletes it.
func deleteOpenVolume(ctx context.Context, b bus.Bus, providerID, accountID string, vol volume.Volume) error {
	// Delete a volume whose store this process owns.
	err := vol.Delete()
	if !errors.Is(err, volume.ErrDeleteThroughStorage) {
		return err
	}

	// Close the volume, then have its owner delete it, each within a deadline
	// since ctx may never end.
	ctx, cancel := context.WithTimeout(ctx, deleteVolumeTimeout)
	defer cancel()
	deleter, deleterRef, err := lookupVolumeDeleter(ctx, b, providerID)
	if err != nil {
		return err
	}
	defer deleterRef.Release()
	deleter.RefuseDeletingAccount(accountID)
	return deleter.DeleteAccountVolume(ctx, accountID)
}

// refuseDeletingAccount makes the account's tracker refuse for good through
// its provider, while the account's entries are DELETING. A provider that is
// not running has no tracker. A failed lookup keeps the entries DELETING, so
// the resume retries.
func refuseDeletingAccount(ctx context.Context, b bus.Bus, providerID, accountID string) error {
	// Look up the running provider without waiting for one to load.
	prov, provRef, err := provider.ExLookupProvider(ctx, b, providerID, true, nil)
	if err != nil || provRef == nil {
		return err
	}
	defer provRef.Release()
	if deleter, ok := prov.(accountVolumeDeleter); ok {
		deleter.RefuseDeletingAccount(accountID)
	}
	return nil
}
