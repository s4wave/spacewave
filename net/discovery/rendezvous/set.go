package rendezvous

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"golang.org/x/crypto/chacha20poly1305"
)

// tokenSnapshot is one immutable published token table.
type tokenSnapshot struct {
	// epoch is the center epoch for which byToken was built.
	epoch uint64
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
	// bcast wakes watchers after Rebuild or Refresh publishes a new snapshot.
	// Match and OpenHint never touch bcast.
	bcast broadcast.Broadcast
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
	// Derive each entry's discovery key and its three live tokens, reusing the
	// zero-salt HKDF extract HMAC across all entries and one token HMAC per entry.
	e := EpochAt(t)
	startEpoch := uint64(0)
	if e > 0 {
		startEpoch = e - 1
	}
	byToken := make(map[Token]ScopeEntry, len(entries)*3)
	keys := make(map[ScopeEntry][]byte, len(entries))
	extract := hmac.New(sha256.New, hkdfZeroSalt)
	var (
		prkBuf   [sha256.Size]byte
		epochBuf [8]byte
		sumBuf   [sha256.Size]byte
		token    Token
	)
	for _, entry := range entries {
		if len(entry.Key) < 16 {
			continue
		}
		extract.Reset()
		_, _ = extract.Write(entry.Key)
		prk := extract.Sum(prkBuf[:0])
		expand := hmac.New(sha256.New, prk)
		_, _ = expand.Write(hkdfInfoBlock)
		discoveryKey := expand.Sum(make([]byte, 0, chacha20poly1305.KeySize))

		scopeEntry := ScopeEntry{Scope: entry.Scope, ID: entry.ID}
		keys[scopeEntry] = discoveryKey
		mac := hmac.New(sha256.New, discoveryKey)
		for de := startEpoch; de <= e+1; de++ {
			mac.Reset()
			_, _ = mac.Write(tokenPrefixBytes)
			binary.BigEndian.PutUint64(epochBuf[:], de)
			_, _ = mac.Write(epochBuf[:])
			copy(token[:], mac.Sum(sumBuf[:0])[:TokenSize])
			byToken[token] = scopeEntry
		}
	}

	// Swap the immutable snapshot and wake any watchers.
	s.snap.Store(&tokenSnapshot{epoch: e, byToken: byToken, keys: keys})
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})
}

// Refresh advances the published [epoch-1, epoch, epoch+1] token window to t
// using the already-derived discovery keys when the epoch has moved.
func (s *Set) Refresh(t time.Time) {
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
	for scopeEntry, discoveryKey := range snap.keys {
		for de := startEpoch; de <= e+1; de++ {
			byToken[TokenAt(discoveryKey, de)] = scopeEntry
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

// OpenHint decrypts a sealed peer ID hint matched to entry's scope. It
// returns the peer ID and reports whether the hint was authentic and current.
func (s *Set) OpenHint(entry ScopeEntry, hint []byte) ([]byte, bool) {
	return s.openHint(entry, Token{}, hint, false)
}

// OpenHintForToken decrypts a token-bound sealed hint matched to entry's
// scope and token, rejecting hints replayed under another epoch's token.
func (s *Set) OpenHintForToken(entry ScopeEntry, token Token, hint []byte) ([]byte, bool) {
	return s.openHint(entry, token, hint, true)
}

// openHint decrypts hint under entry's discovery key with optional token AAD.
func (s *Set) openHint(entry ScopeEntry, token Token, hint []byte, bindToken bool) ([]byte, bool) {
	// Read the discovery key under the current snapshot.
	snap := s.snap.Load()
	if snap == nil {
		return nil, false
	}
	key, ok := snap.keys[entry]
	if !ok {
		return nil, false
	}

	// Open the AEAD hint: nonce is its first 12 bytes, ciphertext the rest.
	c, err := chacha20poly1305.New(key)
	if err != nil || len(hint) < c.NonceSize()+1 {
		return nil, false
	}
	aad := tokenPrefixBytes
	if bindToken {
		var aadBuf [len(tokenPrefix) + TokenSize]byte
		copy(aadBuf[:], tokenPrefixBytes)
		copy(aadBuf[len(tokenPrefix):], token[:])
		aad = aadBuf[:]
	}
	nonce, sealed := hint[:c.NonceSize()], hint[c.NonceSize():]
	peerID, err := c.Open(nil, nonce, sealed, aad)
	if err != nil {
		return nil, false
	}
	return peerID, true
}
