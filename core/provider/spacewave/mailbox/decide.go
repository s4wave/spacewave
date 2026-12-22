package mailbox

import (
	"context"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
)

// Decide accepts or rejects a pending entry on the owner's word: an accept
// admits the redeemer of any usable invite, whatever conditions it carries.
func (m *Mailbox) Decide(ctx context.Context, soID string, entryID int64, accept bool) error {
	// Find the entry.
	if entryID == 0 {
		return errors.New("entry id is required")
	}
	entries, err := m.Pending(ctx, soID)
	if err != nil {
		return err
	}
	i := indexEntry(entries, entryID)
	if i < 0 {
		return errors.New("mailbox entry not found")
	}

	// Admit the redeemer before recording an accept.
	if accept {
		if _, err := m.owner.Admit(ctx, soID, entries[i], false); err != nil {
			return err
		}
	}
	return m.settle(ctx, soID, entryID, accept)
}

// DecidePending decides every pending entry of a Space under its invite's
// conditions, in order.
func (m *Mailbox) DecidePending(ctx context.Context, soID string) error {
	// Read the mailbox.
	entries, err := m.Pending(ctx, soID)
	if err != nil {
		return err
	}

	// Decide each entry.
	for _, entry := range entries {
		if err := m.decideByInvite(ctx, soID, entry); err != nil {
			return err
		}
	}
	return nil
}

// decideReceived decides a received entry if it is still pending.
func (m *Mailbox) decideReceived(ctx context.Context, key entryKey) error {
	entry := m.find(key.soID, key.entryID)
	if entry == nil || !m.owner.CanDecide() {
		return nil
	}
	return m.decideByInvite(ctx, key.soID, entry)
}

// decideByInvite accepts an entry its invite admits, rejects an invalid or
// refused one, and leaves a request that waits for the owner pending.
func (m *Mailbox) decideByInvite(ctx context.Context, soID string, entry *api.MailboxEntry) error {
	admitted, err := m.owner.Admit(ctx, soID, entry, true)
	var invalid *InvalidEntryError
	switch {
	case errors.As(err, &invalid):
		return m.settle(ctx, soID, entry.GetId(), false)
	case err != nil || !admitted:
		return err
	default:
		return m.settle(ctx, soID, entry.GetId(), true)
	}
}

// settle records a decision in the cloud and drops the entry.
func (m *Mailbox) settle(ctx context.Context, soID string, entryID int64, accept bool) error {
	if err := m.owner.Settle(ctx, soID, entryID, accept); err != nil {
		return err
	}
	m.remove(soID, entryID)
	return nil
}
