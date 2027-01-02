package inmem

import (
	"sync"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/coord"
)

// scopeKey identifies a scope without the participant that uses it.
type scopeKey struct {
	volumeID      string
	objectStoreID string
	key           string
}

// newScopeKey returns the key of scope.
func newScopeKey(scope coord.Scope) scopeKey {
	return scopeKey{
		volumeID:      scope.VolumeID,
		objectStoreID: scope.ObjectStoreID,
		key:           scope.Key,
	}
}

// scopeState is the coordination state of one scope. The coordinator's mutex
// guards it.
type scopeState struct {
	// generation is the last published generation, or zero.
	generation uint64
	// root is the last published root.
	root *bucket.ObjectRef
	// lastKeyPrefix is the key prefix invalidated by the most recent publish
	// that carried one. Replayed events carry it so a watcher that missed the
	// live publish still observes the outstanding invalidation.
	lastKeyPrefix []byte
	// locked reports whether a write lease holds the scope.
	locked bool
	// grants counts the leases granted, so a waiter asks each holder once.
	grants uint64
	// waiters counts the callers waiting on unlocked.
	waiters int
	// unlocked wakes the waiters of this scope alone.
	unlocked *sync.Cond
	// watchers holds the open watches by id.
	watchers map[uint64]*watch
}

// newScopeState returns an unlocked scope with nothing published, whose waiters
// wait under mu.
func newScopeState(mu *sync.Mutex) *scopeState {
	return &scopeState{
		unlocked: sync.NewCond(mu),
		watchers: make(map[uint64]*watch),
	}
}

// idle reports whether the scope is unused and equal to a new one.
func (s *scopeState) idle() bool {
	return !s.locked && s.waiters == 0 && len(s.watchers) == 0 &&
		s.generation == 0 && s.root == nil && s.lastKeyPrefix == nil
}

// snapshot returns the published generation and root.
func (s *scopeState) snapshot(scope coord.Scope) *coord.Snapshot {
	return &coord.Snapshot{
		VolumeID:      scope.VolumeID,
		ObjectStoreID: scope.ObjectStoreID,
		Generation:    s.generation,
		Root:          s.root.Clone(),
	}
}

// snapshotEvent returns the event that replays the published state.
func (s *scopeState) snapshotEvent(scope coord.Scope) coord.Event {
	return coord.Event{
		VolumeID:         scope.VolumeID,
		ObjectStoreID:    scope.ObjectStoreID,
		Generation:       s.generation,
		RootChanged:      s.root.Clone(),
		KeyPrefixChanged: append([]byte(nil), s.lastKeyPrefix...),
	}
}

// publishLocked sends event to every watcher of the scope.
func (s *scopeState) publishLocked(event coord.Event) {
	// Copy what the caller may change, and keep the prefix for replays.
	event.RootChanged = event.RootChanged.Clone()
	if event.KeyPrefixChanged != nil {
		event.KeyPrefixChanged = append([]byte(nil), event.KeyPrefixChanged...)
		s.lastKeyPrefix = append([]byte(nil), event.KeyPrefixChanged...)
	}

	// Send the event to each watcher without waiting for its reader.
	for _, watch := range s.watchers {
		watch.sendLocked(event, s.root)
	}
}
