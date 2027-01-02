package rendezvous

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/broadcast"
)

// tokenSnapshot is one immutable published token table.
type tokenSnapshot struct {
	// epoch is the center epoch for which byToken was built.
	epoch uint64
	// byToken maps each live token to its scope entry.
	byToken map[Token]ScopeEntry
	// keys maps each scope entry to its subkeys, so a matched beacon's hint
	// opens without a second lookup and each scope's tokens can be minted
	// fresh for advertising.
	keys map[ScopeEntry]Keys
}

// Set is a live rendezvous token table. Readers match a beacon with one
// atomic pointer load and one map lookup; writers swap the whole snapshot on
// a mount, unmount, key-epoch rotation, or epoch tick.
type Set struct {
	// writeMtx serializes Rebuild and Refresh, so a Refresh that started from an
	// older table never replaces the one a Rebuild published meanwhile.
	writeMtx sync.Mutex
	// snap holds the current immutable tokenSnapshot.
	snap atomic.Pointer[tokenSnapshot]
	// bcast wakes watchers after Rebuild or Refresh publishes a new snapshot.
	// Match and OpenHint never touch bcast.
	bcast broadcast.Broadcast
}

// NewSet constructs an empty rendezvous token set.
func NewSet() *Set {
	s := &Set{}
	s.snap.Store(&tokenSnapshot{
		byToken: make(map[Token]ScopeEntry),
		keys:    make(map[ScopeEntry]Keys),
	})
	return s
}

// Rebuild replaces the token table with one entry per given scope source.
// Each key is a raw source symmetric key; each token table covers
// [epoch-1, epoch, epoch+1] at the given time. Rebuild runs outside every
// stream and request path.
func (s *Set) Rebuild(t time.Time, entries []Entry) {
	// Publish after any Refresh of the table this one replaces.
	s.writeMtx.Lock()
	defer s.writeMtx.Unlock()

	// Derive each entry's subkeys and its three live tokens. A source key too
	// short to carry entropy contributes no tokens.
	e := EpochAt(t)
	startEpoch := uint64(0)
	if e > 0 {
		startEpoch = e - 1
	}
	byToken := make(map[Token]ScopeEntry, len(entries)*3)
	keys := make(map[ScopeEntry]Keys, len(entries))
	for _, entry := range entries {
		k, err := DeriveKeys(entry.Key)
		if err != nil {
			continue
		}
		scopeEntry := ScopeEntry{Scope: entry.Scope, ID: entry.ID}
		keys[scopeEntry] = k
		for de := startEpoch; de <= e+1; de++ {
			byToken[TokenAt(k.Token, de)] = scopeEntry
		}
	}

	// Swap the immutable snapshot and wake any watchers.
	s.snap.Store(&tokenSnapshot{epoch: e, byToken: byToken, keys: keys})
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})
}

// Refresh advances the published [epoch-1, epoch, epoch+1] token window to t
// using the already-derived token subkeys when the epoch has moved.
func (s *Set) Refresh(t time.Time) {
	// Keep the table unchanged between reading and replacing it.
	s.writeMtx.Lock()
	defer s.writeMtx.Unlock()

	// Skip the rebuild when the current snapshot already covers t's epoch.
	snap := s.snap.Load()
	e := EpochAt(t)
	if snap == nil || len(snap.keys) == 0 || snap.epoch == e {
		return
	}

	// Recompute the three live tokens per scope from the derived keys.
	startEpoch := uint64(0)
	if e > 0 {
		startEpoch = e - 1
	}
	byToken := make(map[Token]ScopeEntry, len(snap.keys)*3)
	for scopeEntry, k := range snap.keys {
		for de := startEpoch; de <= e+1; de++ {
			byToken[TokenAt(k.Token, de)] = scopeEntry
		}
	}

	// Swap the immutable snapshot and wake any watchers.
	s.snap.Store(&tokenSnapshot{epoch: e, byToken: byToken, keys: snap.keys})
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})
}

// WaitChange returns a channel that closes when Rebuild or Refresh publishes
// a newer snapshot.
func (s *Set) WaitChange() <-chan struct{} {
	var ch <-chan struct{}
	s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		ch = getWaitCh()
	})
	return ch
}

// Match reports whether token belongs to a live scope source, and returns
// that entry. The lookup is one atomic load and one map lookup, with no
// locks, no AEAD work, and no allocations.
func (s *Set) Match(token Token) (ScopeEntry, bool) {
	snap := s.snap.Load()
	if snap == nil {
		return ScopeEntry{}, false
	}
	entry, ok := snap.byToken[token]
	return entry, ok
}

// OpenHint decrypts a hint matched to entry's scope by token, rejecting a
// hint replayed beside any other token. It returns the sealed payload and
// reports whether the hint was authentic and current.
func (s *Set) OpenHint(entry ScopeEntry, token Token, hint []byte) ([]byte, bool) {
	// Read the scope's hint subkey under the current snapshot.
	snap := s.snap.Load()
	if snap == nil {
		return nil, false
	}
	k, ok := snap.keys[entry]
	if !ok {
		return nil, false
	}

	// Open the hint bound to the beacon's token.
	return OpenHint(k.Hint, token, hint)
}
