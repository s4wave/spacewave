package rendezvous

import (
	"sync/atomic"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// tokenSnapshot is one immutable published token table.
type tokenSnapshot struct {
	// byToken maps each live token to its scope entry.
	byToken map[Token]ScopeEntry
	// keys maps each scope entry to its discovery key, so a received
	// sealed peer ID hint can be opened without a second lookup.
	keys map[ScopeEntry][]byte
}

// Set is a live rendezvous token table. Readers match a beacon with one
// atomic pointer load and one map lookup; writers swap the whole snapshot on
// a mount, unmount, key-epoch rotation, or epoch tick.
type Set struct {
	// snap holds the current immutable tokenSnapshot.
	snap atomic.Pointer[tokenSnapshot]
}

// NewSet constructs an empty rendezvous token set.
func NewSet() *Set {
	s := &Set{}
	s.snap.Store(&tokenSnapshot{
		byToken: make(map[Token]ScopeEntry),
		keys:    make(map[ScopeEntry][]byte),
	})
	return s
}

// Rebuild replaces the token table with one entry per given scope source.
// Each key is a raw source symmetric key; each token table covers
// [epoch-1, epoch, epoch+1] at the given time. Rebuild runs outside every
// stream and request path.
func (s *Set) Rebuild(t time.Time, entries []Entry) {
	// Derive each entry's discovery key and its three live tokens.
	e := EpochAt(t)
	byToken := make(map[Token]ScopeEntry, len(entries)*3)
	keys := make(map[ScopeEntry][]byte, len(entries))
	for _, entry := range entries {
		discoveryKey, err := DeriveKey(entry.Key)
		if err != nil {
			continue
		}
		scopeEntry := ScopeEntry{Scope: entry.Scope, ID: entry.ID}
		keys[scopeEntry] = discoveryKey
		for de := e - 1; de <= e+1; de++ {
			byToken[TokenAt(discoveryKey, de)] = scopeEntry
		}
	}

	// Swap the immutable snapshot so readers never see a partial table.
	s.snap.Store(&tokenSnapshot{byToken: byToken, keys: keys})
}

// Match reports whether token belongs to a live scope source, and returns
// that entry. The lookup is one atomic load and one map lookup, with no
// locks, no AEAD work, and no allocations.
func (s *Set) Match(token Token) (ScopeEntry, bool) {
	entry, ok := s.snap.Load().byToken[token]
	return entry, ok
}

// OpenHint decrypts a sealed peer ID hint matched to entry's scope. It
// returns the peer ID and reports whether the hint was authentic and current.
func (s *Set) OpenHint(entry ScopeEntry, hint []byte) ([]byte, bool) {
	// Read the discovery key under the current snapshot.
	snap := s.snap.Load()
	key, ok := snap.keys[entry]
	if !ok {
		return nil, false
	}

	// Open the AEAD hint: nonce is its first 12 bytes, ciphertext the rest.
	c, err := chacha20poly1305.New(key)
	if err != nil || len(hint) < c.NonceSize()+1 {
		return nil, false
	}
	nonce, sealed := hint[:c.NonceSize()], hint[c.NonceSize():]
	peerID, err := c.Open(nil, nonce, sealed, []byte(tokenPrefix))
	if err != nil {
		return nil, false
	}
	return peerID, true
}
