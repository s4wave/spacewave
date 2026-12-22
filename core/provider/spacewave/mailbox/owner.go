package mailbox

import (
	"context"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
)

// Owner reads and settles the mailboxes of the Spaces an account owns. Each
// call resolves the client it signs with, so none outlives a lock.
type Owner interface {
	// CanDecide reports whether the account may decide entries at all, which a
	// read-only or signed-out account may not.
	CanDecide() bool
	// FetchPending reads the pending entries of a Space's mailbox. A Space whose
	// mailbox the account may not read has none.
	FetchPending(ctx context.Context, soID string) ([]*api.MailboxEntry, error)
	// Admit adds the redeemer of entry to the Space and reports whether it did.
	//
	// With conditional set, the invite's conditions decide first, and a request
	// that waits for the owner is not admitted and returns no error. An entry
	// that can never be accepted returns an InvalidEntryError.
	Admit(ctx context.Context, soID string, entry *api.MailboxEntry, conditional bool) (bool, error)
	// Settle records the decision of an entry in the cloud.
	Settle(ctx context.Context, soID string, entryID int64, accept bool) error
}

// InvalidEntryError marks an entry that can never be accepted, which the owner
// rejects so the mailbox drains.
type InvalidEntryError struct {
	// Err is the reason the entry is invalid.
	Err error
}

// Error returns the reason the entry is invalid.
func (e *InvalidEntryError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the reason the entry is invalid.
func (e *InvalidEntryError) Unwrap() error {
	return e.Err
}
