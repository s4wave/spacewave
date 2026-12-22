// Package mailbox tracks the invite redemptions waiting in the cloud mailboxes
// of an account's Spaces.
package mailbox

import (
	"context"

	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/keyed"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/sirupsen/logrus"
)

// statusPending is the status of an entry nobody has decided.
const statusPending = "pending"

// Mailbox holds both sides of an account's cloud mailboxes: the entries waiting
// in the Spaces the account owns, which it decides, and the decisions on the
// requests the account sent to other Spaces.
type Mailbox struct {
	// owner reads and settles the mailboxes of owned Spaces.
	owner Owner
	// decisions decides each received entry, one run at a time for each entry.
	decisions *keyed.Keyed[entryKey, struct{}]

	// bcast fires when an entry or a request changes, and guards the fields below.
	bcast broadcast.Broadcast
	// spaces holds the pending entries of each Space by shared object ID.
	spaces map[string]*spaceMailbox
	// requests holds the last known status of each sent request.
	requests map[Request]string
}

// entryKey identifies one entry of one Space.
type entryKey struct {
	// soID is the Space's shared object ID.
	soID string
	// entryID is the entry's ID within the Space's mailbox.
	entryID int64
}

// New builds the mailboxes of one account. Received entries are decided once
// SetContext is called, and a failed decision retries with retry.
func New(le *logrus.Entry, owner Owner, retry *backoff.Backoff) *Mailbox {
	// Decide each received entry in its own routine, removed once it is done.
	m := &Mailbox{
		owner:    owner,
		spaces:   make(map[string]*spaceMailbox),
		requests: make(map[Request]string),
	}
	m.decisions = keyed.NewKeyedWithLogger(
		func(key entryKey) (keyed.Routine, struct{}) {
			return func(ctx context.Context) error { return m.decideReceived(ctx, key) }, struct{}{}
		},
		le.WithField("subsystem", "mailbox"),
		keyed.WithRetry[entryKey, struct{}](retry),
		keyed.WithExitCb(func(key entryKey, _ keyed.Routine, _ struct{}, err error) {
			if err == nil {
				m.decisions.RemoveKey(key)
			}
		}),
	)
	return m
}

// SetContext decides received entries on ctx.
func (m *Mailbox) SetContext(ctx context.Context) {
	m.decisions.SetContext(ctx, true)
}

// ClearContext stops deciding received entries.
func (m *Mailbox) ClearContext() {
	m.decisions.ClearContext()
}

// Changed returns a channel closed at the next change. Take it before reading,
// so a change between the two is not missed.
func (m *Mailbox) Changed() <-chan struct{} {
	var ch <-chan struct{}
	m.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		ch = getWaitCh()
	})
	return ch
}

// Receive applies an entry the cloud announced at updatedAt, dropping one older
// than the entry already held. An undecided entry is then decided under its
// invite's conditions.
func (m *Mailbox) Receive(soID string, entry *api.MailboxEntry, updatedAt int64) {
	// Ignore an event that names no entry.
	if soID == "" || entry.GetId() == 0 {
		return
	}

	// Update the Space's entries and the request the entry answers.
	entry = entry.CloneVT()
	pending := entry.GetStatus() == "" || entry.GetStatus() == statusPending
	m.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Drop an event that arrived out of order.
		if !m.space(soID).apply(entry, pending, updatedAt) {
			return
		}

		// Tell the request's sender about a decision.
		if !pending {
			m.setRequest(Request{SpaceID: soID, InviteID: entry.GetInviteId(), PeerID: entry.GetPeerId()}, entry.GetStatus())
		}
		broadcast()
	})

	// Decide the entry while the account may.
	if entry.GetStatus() == statusPending && m.owner.CanDecide() {
		m.decisions.SetKey(entryKey{soID: soID, entryID: entry.GetId()}, false)
	}
}

// Invalidate marks every Space's entries as incomplete, because events may have
// been missed. Snapshot keeps returning them until Pending reads them again.
func (m *Mailbox) Invalidate() {
	m.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		for _, space := range m.spaces {
			space.invalidate()
		}
		broadcast()
	})
}
