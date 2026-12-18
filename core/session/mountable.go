package session

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
)

// CheckAccountOpenable returns ErrAccountDeleting when the session list on b
// holds an entry of the provider account in a state other than ACTIVE. Every
// provider's AccessProviderAccount runs it before it takes a reference, so
// every opener of an account, such as a session mount, a Space mount or a
// status watch, is refused alike.
//
// Invariant: no new reference opens an account with a DELETING entry.
// Opening one would recreate a volume the delete removed, or write a new key
// for a session whose key it wiped; once the volume is gone the list is the
// only record left to refuse on. A reference taken before the mark, such as
// the one the delete itself holds, stays valid until released.
//
// The check is by account, not by session, so a session of the account that
// the list does not name is refused too. An account with no entry passes, as
// a new account does before its session is registered. A bus with no session
// controller, such as a provider's own tests, passes. The check lists the
// sessions once per access: a scan of the device's entries, usually under
// ten.
func CheckAccountOpenable(ctx context.Context, b bus.Bus, providerID, accountID string) error {
	// Read the session list, if a session controller runs.
	ctrl, ctrlRef, err := ExLookupSessionController(ctx, b, "", true, nil)
	if err != nil || ctrlRef == nil {
		return err
	}
	defer ctrlRef.Release()
	entries, err := ctrl.ListSessions(ctx)
	if err != nil {
		return err
	}

	// Refuse when any entry of the account is past ACTIVE.
	for _, entry := range entries {
		entryRef := entry.GetSessionRef().GetProviderResourceRef()
		if entry.GetState() != SessionListState_SESSION_LIST_STATE_ACTIVE &&
			entryRef.GetProviderId() == providerID &&
			entryRef.GetProviderAccountId() == accountID {
			return ErrAccountDeleting
		}
	}
	return nil
}

// TakeDeletingRefusal clears refusal when it holds ErrAccountDeleting and
// reports whether it did. An account delete, or a tracker run that finds the
// delete started, records that refusal, so the tracker's waiters fail at once
// and its runs end without a retry; a keyed routine that ended without an
// error does not run again while its key holds any reference. An access that then passes
// CheckAccountOpenable takes the refusal and restarts the tracker, so a
// finished delete does not leave the account closed. The swap is atomic, so
// one access restarts it.
func TakeDeletingRefusal(refusal *ccontainer.CContainer[error]) bool {
	var taken bool
	refusal.SwapValue(func(err error) error {
		if !errors.Is(err, ErrAccountDeleting) {
			return err
		}
		taken = true
		return nil
	})
	return taken
}

// RefuseDeletingTracker records ErrAccountDeleting as the refusal of the
// account tracker under key accountID in rc, if the key has a reference, and
// restarts the tracker. Every tracker run checks its refusal before anything
// else and ends without a retry while it holds ErrAccountDeleting, so a
// tracker that ran through the delete never opens the volume again, whatever
// reruns it later: a retry, or the cloud's account deleted event. Only an
// access that passes CheckAccountOpenable revives it, through
// TakeDeletingRefusal. An account delete calls it after the volume delete
// and before it removes the entries.
//
// refuse runs under rc's lock, before the restart: it records the refusal
// and drops the account the tracker published, so the rerun sees the
// refusal without depending on the session list or on when it runs, no
// waiter gets the account while the old run exits, and nothing waits.
func RefuseDeletingTracker[T any](
	rc *keyed.KeyedRefCount[string, T],
	accountID string,
	refuse func(T),
) {
	rc.RestartRoutine(accountID, func(_ string, tkr T) bool {
		refuse(tkr)
		return true
	})
}

// DeletingRefused reports whether refusal holds ErrAccountDeleting. A tracker
// run checks it first and ends without a retry when it does.
func DeletingRefused(refusal *ccontainer.CContainer[error]) bool {
	return errors.Is(refusal.GetValue(), ErrAccountDeleting)
}
