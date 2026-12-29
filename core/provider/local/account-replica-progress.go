package provider_local

import (
	"github.com/aperturerobotics/util/broadcast"
)

// copyProgressBoard shows how far the account's local copy of each Space is.
type copyProgressBoard struct {
	// bcast guards the fields below and fires when they change.
	bcast broadcast.Broadcast
	// progress is the latest progress by object ID.
	progress map[string]*AccountReplicaCopyState
}

// publish shows a copy of progress, which the caller may go on changing.
func (b *copyProgressBoard) publish(progress *AccountReplicaCopyState) {
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		b.setLocked(progress.GetObjectId(), progress.CloneVT())
		broadcast()
	})
}

// fail shows err on an object's latest progress. A complete copy stays
// complete, since its blocks are durable.
func (b *copyProgressBoard) fail(objectID string, err error) {
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Keep what is already known of the copy.
		progress := b.progress[objectID].CloneVT()
		if progress == nil {
			progress = &AccountReplicaCopyState{ObjectId: objectID}
		}

		// Show the error on it.
		progress.Error = err.Error()
		b.setLocked(objectID, progress)
		broadcast()
	})
}

// remove stops showing an object.
func (b *copyProgressBoard) remove(objectID string) {
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if _, ok := b.progress[objectID]; ok {
			delete(b.progress, objectID)
			broadcast()
		}
	})
}

// snapshot returns a copy of each object's progress, and a channel closed at
// the next change.
func (b *copyProgressBoard) snapshot() ([]*AccountReplicaCopyState, <-chan struct{}) {
	var out []*AccountReplicaCopyState
	var wait <-chan struct{}
	b.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		wait = getWaitCh()
		for _, progress := range b.progress {
			out = append(out, progress.CloneVT())
		}
	})
	return out, wait
}

// setLocked records an object's progress. The caller holds bcast.
func (b *copyProgressBoard) setLocked(objectID string, progress *AccountReplicaCopyState) {
	if b.progress == nil {
		b.progress = make(map[string]*AccountReplicaCopyState)
	}
	b.progress[objectID] = progress
}

// GetAccountCopyProgress returns the progress of each Space's local copy, and a
// channel closed at the next change.
func (a *ProviderAccount) GetAccountCopyProgress() ([]*AccountReplicaCopyState, <-chan struct{}) {
	return a.copyProgress.snapshot()
}
