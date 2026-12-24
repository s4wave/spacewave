package resource_session

import (
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	"github.com/sirupsen/logrus"
)

// ResumeAccountDelete finishes the delete of the account ref names, once any
// of its entries is DELETING; otherwise it does nothing. It never opens the
// account: it turns every entry of the account DELETING, deletes the volume
// through its storage, counting a missing volume as deleted, and then runs
// the unlinks and removes the entries, as deleteProviderAccount would.
//
// The volume should not be open. No new reference opens an account with a
// DELETING entry (session.CheckAccountOpenable), and accountDeleteSem orders
// the resume after an in-process delete. That delete's caller may still be
// releasing its reference when the resume runs, which matters only after a
// failed volume delete: a disk storage then removes a volume about to close,
// whose data the delete meant to remove, and a browser storage refuses and
// the next resume retries.
func ResumeAccountDelete(ctx context.Context, le *logrus.Entry, b bus.Bus, ref *session.SessionRef) error {
	// Look up the session controller and the provider before taking the
	// lock, so a provider that is not loaded yet holds up no other delete.
	sessCtrl, sessCtrlRef, err := session.ExLookupSessionController(ctx, b, "", false, nil)
	if err != nil {
		return errors.Wrap(err, "lookup session controller")
	}
	defer sessCtrlRef.Release()
	provRef := ref.GetProviderResourceRef()
	providerID, accountID := provRef.GetProviderId(), provRef.GetProviderAccountId()
	deleter, deleterRef, err := lookupVolumeDeleter(ctx, b, providerID)
	if err != nil {
		return err
	}
	defer deleterRef.Release()

	// Serialize with any other delete in this process.
	release, err := lockAccountDeletes(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Read the account's entries; resume only a delete that started.
	entries, err := sessCtrl.ListSessions(ctx)
	if err != nil {
		return errors.Wrap(err, "list sessions")
	}
	if !slices.ContainsFunc(filterAccountSessions(entries, providerID, accountID), deleting) {
		return nil
	}

	// Turn any entry registered since DELETING too. Make a tracker still
	// running from before the delete refuse for good, so it closes the
	// volume, then delete the volume without opening the account.
	if _, err := markAccountDeleting(ctx, le, sessCtrl, providerID, accountID); err != nil {
		return err
	}
	deleter.RefuseDeletingAccount(accountID)
	vctx, cancel := context.WithTimeout(ctx, deleteVolumeTimeout)
	err = deleter.DeleteAccountVolume(vctx, accountID)
	cancel()
	if err != nil {
		return errors.Wrap(err, "delete the account volume")
	}
	return finishAccountDelete(ctx, le, b, sessCtrl, providerID, accountID)
}

// deleting reports whether entry is DELETING.
func deleting(entry *session.SessionListEntry) bool {
	return entry.GetState() == session.SessionListState_SESSION_LIST_STATE_DELETING
}

// accountVolumeDeleter is a provider that removes an account's volume without
// opening it.
type accountVolumeDeleter interface {
	// DeleteAccountVolume removes the account's volume without opening it.
	DeleteAccountVolume(ctx context.Context, accountID string) error
	// RefuseDeletingAccount makes the account's tracker, if it has a
	// reference, refuse for good, and restarts it.
	RefuseDeletingAccount(accountID string)
}

// lookupVolumeDeleter looks up the provider, waiting until it loads, and
// returns it as an accountVolumeDeleter with its reference.
func lookupVolumeDeleter(ctx context.Context, b bus.Bus, providerID string) (accountVolumeDeleter, directive.Reference, error) {
	// Look up the provider and require it to delete volumes.
	prov, provRef, err := provider.ExLookupProvider(ctx, b, providerID, false, nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "lookup provider")
	}
	deleter, ok := prov.(accountVolumeDeleter)
	if !ok {
		provRef.Release()
		return nil, nil, errors.Errorf("provider %s cannot delete an account volume", providerID)
	}
	return deleter, provRef, nil
}

// ResumeAccountDeletes finishes, through ResumeAccountDelete, the delete of
// every account with a DELETING entry. The resource root runs it once at
// startup; it reads the session list and opens no account. A failure on one
// account is logged and the walk goes on to the next.
func ResumeAccountDeletes(ctx context.Context, le *logrus.Entry, b bus.Bus) error {
	// List the sessions.
	sessCtrl, sessCtrlRef, err := session.ExLookupSessionController(ctx, b, "", false, nil)
	if err != nil {
		return errors.Wrap(err, "lookup session controller")
	}
	entries, err := sessCtrl.ListSessions(ctx)
	sessCtrlRef.Release()
	if err != nil {
		return errors.Wrap(err, "list sessions")
	}

	// Resume each account with a DELETING entry, once.
	type accountKey struct{ providerID, accountID string }
	seen := make(map[accountKey]struct{})
	for _, entry := range entries {
		if !deleting(entry) {
			continue
		}
		provRef := entry.GetSessionRef().GetProviderResourceRef()
		key := accountKey{provRef.GetProviderId(), provRef.GetProviderAccountId()}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		ale := le.WithField("account-id", key.accountID)
		if err := ResumeAccountDelete(ctx, ale, b, entry.GetSessionRef()); err != nil {
			ale.WithError(err).Warn("failed to finish the account delete")
		}
	}
	return ctx.Err()
}
