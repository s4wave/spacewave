package mailbox

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/seedflight"
)

// spaceMailbox holds the pending entries of one Space, guarded by
// Mailbox.bcast.
type spaceMailbox struct {
	// entries holds the pending entries. Replace it; never change it or its
	// entries in place, because readers keep what they were given.
	entries []*api.MailboxEntry
	// complete reports that entries lists the whole mailbox: a fetch read it and
	// every event since was applied. An event alone never completes it.
	complete bool
	// rev counts the changes to entries, so a fetch that raced one starts over.
	rev uint64
	// updatedAt is when the cloud last changed each entry it announced.
	updatedAt map[int64]int64
	// seed shares one fetch among concurrent readers.
	seed seedflight.Seed
}

// Pending returns the pending entries of a Space, reading the cloud unless the
// held entries are complete. Concurrent callers share one read. An account that
// may not decide entries sees none.
func (m *Mailbox) Pending(ctx context.Context, soID string) ([]*api.MailboxEntry, error) {
	// Forget the entries of an account that lost access.
	if soID == "" {
		return nil, errors.New("shared object id is required")
	}
	if !m.owner.CanDecide() {
		m.clear(soID)
		return nil, nil
	}

	// Read the mailbox once for every caller waiting on it.
	var space *spaceMailbox
	m.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		space = m.space(soID)
	})
	err := space.seed.RunWhenReady(
		ctx,
		&m.bcast,
		func() bool { return space.complete },
		func(ctx context.Context) error { return m.fetch(ctx, soID, space) },
	)
	if err != nil {
		return nil, err
	}
	return m.Snapshot(soID), nil
}

// Snapshot returns the entries held for a Space without reading the cloud. The
// caller must not change them.
func (m *Mailbox) Snapshot(soID string) []*api.MailboxEntry {
	var entries []*api.MailboxEntry
	m.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if space := m.spaces[soID]; space != nil {
			entries = space.entries
		}
	})
	return entries
}

// fetch reads the Space's mailbox until no event changed it during the read.
func (m *Mailbox) fetch(ctx context.Context, soID string, space *spaceMailbox) error {
	for {
		// Read the mailbox at a known revision.
		var rev uint64
		m.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			rev = space.rev
		})
		entries, err := m.owner.FetchPending(ctx, soID)
		if err != nil {
			return err
		}
		entries = slices.DeleteFunc(entries, func(entry *api.MailboxEntry) bool {
			return entry.GetStatus() != statusPending
		})

		// Keep what was read unless an event overtook it.
		var kept bool
		m.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			if kept = space.rev == rev; kept {
				space.entries, space.complete = entries, true
				broadcast()
			}
		})
		if kept {
			return nil
		}
	}
}

// find returns the held entry with entryID, or nil.
func (m *Mailbox) find(soID string, entryID int64) *api.MailboxEntry {
	entries := m.Snapshot(soID)
	if i := indexEntry(entries, entryID); i >= 0 {
		return entries[i]
	}
	return nil
}

// remove drops a decided entry.
func (m *Mailbox) remove(soID string, entryID int64) {
	m.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		m.space(soID).remove(entryID)
		broadcast()
	})
}

// clear forgets the entries of a Space.
func (m *Mailbox) clear(soID string) {
	m.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if space := m.spaces[soID]; space != nil && (space.complete || len(space.entries) != 0) {
			space.invalidate()
			space.entries = nil
			broadcast()
		}
	})
}

// space returns the mailbox of a Space, creating it on first use. The caller
// holds bcast.
func (m *Mailbox) space(soID string) *spaceMailbox {
	space := m.spaces[soID]
	if space == nil {
		space = &spaceMailbox{updatedAt: make(map[int64]int64)}
		m.spaces[soID] = space
	}
	return space
}

// apply stores a pending entry or drops a decided one, and reports whether the
// event was newer than what is held.
func (s *spaceMailbox) apply(entry *api.MailboxEntry, pending bool, updatedAt int64) bool {
	// Refuse an event the held entry already reflects.
	id := entry.GetId()
	if last, ok := s.updatedAt[id]; ok && updatedAt != 0 && updatedAt <= last {
		return false
	}
	s.updatedAt[id] = updatedAt

	// Drop a decided entry.
	if !pending {
		s.remove(id)
		return true
	}

	// Replace the entry in place, or add it at the end.
	s.rev++
	s.entries = slices.Clone(s.entries)
	if i := indexEntry(s.entries, id); i >= 0 {
		s.entries[i] = entry
		return true
	}
	s.entries = append(s.entries, entry)
	return true
}

// remove drops the entry with entryID.
func (s *spaceMailbox) remove(entryID int64) {
	s.rev++
	s.entries = slices.DeleteFunc(slices.Clone(s.entries), func(entry *api.MailboxEntry) bool {
		return entry.GetId() == entryID
	})
}

// invalidate marks the entries incomplete and forgets the event order, so a
// read in progress starts over.
func (s *spaceMailbox) invalidate() {
	s.rev++
	s.complete = false
	clear(s.updatedAt)
}

// indexEntry returns the index of the entry with entryID, or -1.
func indexEntry(entries []*api.MailboxEntry, entryID int64) int {
	return slices.IndexFunc(entries, func(entry *api.MailboxEntry) bool {
		return entry.GetId() == entryID
	})
}
