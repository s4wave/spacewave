package entitykeystore

import (
	"crypto/ed25519"
	"slices"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/scrub"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// EntityKeyStore tracks unlocked entity private keys in memory.
//
// Lifetime invariants:
//   - Keys live only in this process's memory. Nothing writes them to disk,
//     so a restarted daemon starts with every store empty.
//   - While refs > 0 the keys stay. When the last ref is released, the keys
//     scrub after grace unless a new ref arrives first.
//   - The Spacewave provider holds one ref on an account's store exactly while
//     the session controller lists a session of that account, so a signed-in
//     account keeps the key it unlocked. When the account's last session leaves
//     the list (sign-out or delete), the provider scrubs the store at once with
//     LockAll before it releases that ref.
//   - Every scrub zeroes the key bytes before dropping the entry.
type EntityKeyStore struct {
	// bcast guards keys.
	bcast broadcast.Broadcast
	// keys contains unlocked private keys keyed by peer ID.
	keys map[peer.ID]bifrost_crypto.PrivKey
	// grace is the delay after the last retention ref drops before keys scrub.
	grace time.Duration
	// refs is the number of active retention refs.
	refs int
	// graceTimer is the pending last-ref-drop scrub timer.
	graceTimer *time.Timer
	// graceSeq invalidates timer callbacks after cancellation.
	graceSeq uint64
}

// DefaultEntityKeyStoreGrace is the default post-release key retention window.
const DefaultEntityKeyStoreGrace = 30 * time.Second

// MultiSigContext is the signing context for multi-sig actions.
const MultiSigContext = "spacewave 2026-03-19 multi-sig action v2."

// NewEntityKeyStore creates a new EntityKeyStore.
func NewEntityKeyStore() *EntityKeyStore {
	return NewEntityKeyStoreWithGrace(DefaultEntityKeyStoreGrace)
}

// NewEntityKeyStoreWithGrace creates a new EntityKeyStore with a grace timer.
func NewEntityKeyStoreWithGrace(grace time.Duration) *EntityKeyStore {
	return &EntityKeyStore{
		keys:  make(map[peer.ID]bifrost_crypto.PrivKey),
		grace: grace,
	}
}

// Retain keeps unlocked entity keys alive until the returned ref is released.
func (s *EntityKeyStore) Retain() *EntityKeyStoreRef {
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		s.refs++
		s.graceSeq++
		if s.graceTimer != nil {
			s.graceTimer.Stop()
			s.graceTimer = nil
		}
	})
	return &EntityKeyStoreRef{store: s}
}

// Unlock stores an unlocked private key for the given peer ID and broadcasts.
// It scrubs the key it replaces unless that key shares privKey's memory, so
// unlocking the stored key again leaves it usable.
func (s *EntityKeyStore) Unlock(peerID peer.ID, privKey bifrost_crypto.PrivKey) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if prev := s.keys[peerID]; !samePrivKeyMemory(prev, privKey) {
			scrubPrivKey(prev)
		}
		s.keys[peerID] = privKey
		broadcast()
	})
}

// Lock removes the private key for the given peer ID and broadcasts.
func (s *EntityKeyStore) Lock(peerID peer.ID) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		scrubPrivKey(s.keys[peerID])
		delete(s.keys, peerID)
		broadcast()
	})
}

// LockAll removes all unlocked private keys and broadcasts.
func (s *EntityKeyStore) LockAll() {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Scrub every key before clearing its entry.
		for _, key := range s.keys {
			scrubPrivKey(key)
		}
		clear(s.keys)

		// Invalidate pending retention expiry and notify watchers.
		s.graceSeq++
		if s.graceTimer != nil {
			s.graceTimer.Stop()
			s.graceTimer = nil
		}
		broadcast()
	})
}

// IsUnlocked returns whether the given peer ID has an unlocked key.
func (s *EntityKeyStore) IsUnlocked(peerID peer.ID) bool {
	var unlocked bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		_, unlocked = s.keys[peerID]
	})
	return unlocked
}

// GetUnlockedCount returns the number of unlocked keys.
func (s *EntityKeyStore) GetUnlockedCount() int {
	var count int
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		count = len(s.keys)
	})
	return count
}

// GetAnyUnlockedKey returns one unlocked key using deterministic peer ordering.
func (s *EntityKeyStore) GetAnyUnlockedKey() (bifrost_crypto.PrivKey, peer.ID, bool) {
	// Snapshot the unlocked peer IDs.
	var peerIDs []peer.ID
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for id := range s.keys {
			peerIDs = append(peerIDs, id)
		}
	})
	if len(peerIDs) == 0 {
		return nil, "", false
	}

	// Select the first peer in deterministic order.
	slices.SortFunc(peerIDs, func(a, b peer.ID) int {
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})

	// Read the selected key, which may have been locked since the snapshot.
	var priv bifrost_crypto.PrivKey
	var ok bool
	pid := peerIDs[0]
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		priv, ok = s.keys[pid]
	})
	if !ok {
		return nil, "", false
	}
	return priv, pid, true
}

// GetUnlockedKeys returns snapshots of all unlocked private keys.
func (s *EntityKeyStore) GetUnlockedKeys() []bifrost_crypto.PrivKey {
	var keys []bifrost_crypto.PrivKey
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, key := range s.keys {
			keys = append(keys, key)
		}
	})
	return keys
}

// SignRaw signs payload with one unlocked entity key.
func (s *EntityKeyStore) SignRaw(peerID peer.ID, payload []byte) ([]byte, error) {
	var privKey bifrost_crypto.PrivKey
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		privKey = s.keys[peerID]
	})
	if privKey == nil {
		return nil, nil
	}
	return privKey.Sign(payload)
}

// SignAll signs the MultiSigActionEnvelope bytes with all unlocked keys using
// the multi-sig signing context and returns the signatures. Returns nil if no
// keys are unlocked.
func (s *EntityKeyStore) SignAll(envelope []byte) ([]*api.EntitySignature, error) {
	// Snapshot the unlocked signers.
	type keyEntry struct {
		peerID  peer.ID
		privKey bifrost_crypto.PrivKey
	}
	var entries []keyEntry
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for id, key := range s.keys {
			entries = append(entries, keyEntry{peerID: id, privKey: key})
		}
	})
	if len(entries) == 0 {
		return nil, nil
	}

	// Sign the same timestamped payload with each unlocked key.
	now := timestamppb.New(time.Now().Truncate(time.Millisecond))
	payload := BuildMultiSigPayload(now, envelope)
	sigs := make([]*api.EntitySignature, 0, len(entries))
	for _, entry := range entries {
		sig, err := entry.privKey.Sign(payload)
		if err != nil {
			return nil, err
		}
		sigs = append(sigs, &api.EntitySignature{
			PeerId:    entry.peerID.String(),
			Signature: sig,
			SignedAt:  now,
		})
	}
	return sigs, nil
}

// BuildMultiSigPayload constructs the signing payload for a multi-sig action.
func BuildMultiSigPayload(signedAt *timestamppb.Timestamp, envelope []byte) []byte {
	// Encode the context and timestamp before the action envelope.
	ctx := []byte(MultiSigContext)
	ts, _ := signedAt.MarshalVT()
	payload := make([]byte, 0, len(ctx)+len(ts)+len(envelope))
	payload = append(payload, ctx...)
	payload = append(payload, ts...)
	payload = append(payload, envelope...)
	return payload
}

// GetUnlockedKeysAndPeerIDs returns snapshots of all unlocked private keys and
// their corresponding peer ID strings.
func (s *EntityKeyStore) GetUnlockedKeysAndPeerIDs() ([]bifrost_crypto.PrivKey, []string) {
	var keys []bifrost_crypto.PrivKey
	var peerIDs []string
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for id, key := range s.keys {
			keys = append(keys, key)
			peerIDs = append(peerIDs, id.String())
		}
	})
	return keys, peerIDs
}

// SnapshotUnlockedPeers returns the unlocked peers and optionally watches changes.
// With watch enabled, it captures the wake channel before reading peers so a
// concurrent change wakes the consumer even when included in the snapshot.
func (s *EntityKeyStore) SnapshotUnlockedPeers(watch bool) (map[peer.ID]bool, <-chan struct{}) {
	// Capture the wakeup before reading peers when the consumer watches changes.
	var waitCh <-chan struct{}
	if watch {
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			waitCh = getWaitCh()
		})
	}

	// Copy peers after releasing the wakeup lock, preserving the watch order.
	result := make(map[peer.ID]bool)
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for id := range s.keys {
			result[id] = true
		}
	})
	return result, waitCh
}

// WatchUnlockedCount returns the unlocked key count and wait channel.
func (s *EntityKeyStore) WatchUnlockedCount() (int, <-chan struct{}) {
	var count int
	var ch <-chan struct{}
	s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		count = len(s.keys)
		ch = getWaitCh()
	})
	return count, ch
}

// releaseRef starts expiry after the last retention is released.
func (s *EntityKeyStore) releaseRef() {
	// Schedule expiry under the same lock that counts retained references.
	var expireNow bool
	var seq uint64
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Drop an active retention and stop when another remains.
		if s.refs == 0 {
			return
		}
		s.refs--
		if s.refs != 0 {
			return
		}

		// Invalidate older callbacks and handle an empty key set.
		s.graceSeq++
		seq = s.graceSeq
		if len(s.keys) == 0 {
			if s.graceTimer != nil {
				s.graceTimer.Stop()
				s.graceTimer = nil
			}
			return
		}

		// Expire immediately or schedule the configured grace period.
		if s.grace <= 0 {
			expireNow = true
			return
		}
		if s.graceTimer != nil {
			s.graceTimer.Stop()
		}
		s.graceTimer = time.AfterFunc(s.grace, func() {
			s.expireGrace(seq)
		})
	})

	// Run immediate expiry after releasing the broadcast lock.
	if expireNow {
		s.expireGrace(seq)
	}
}

// expireGrace scrubs keys only for the current unretained generation.
func (s *EntityKeyStore) expireGrace(seq uint64) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Ignore an expiry cancelled by a newer retention.
		if s.refs != 0 || s.graceSeq != seq {
			return
		}

		// Scrub expired keys and notify watchers.
		for _, key := range s.keys {
			scrubPrivKey(key)
		}
		clear(s.keys)
		s.graceTimer = nil
		broadcast()
	})
}

// scrubPrivKey clears writable Ed25519 private key bytes.
func scrubPrivKey(priv bifrost_crypto.PrivKey) {
	if k := stdKeyBytes(priv); k != nil {
		scrub.Scrub(k)
	}
}

// samePrivKeyMemory reports whether two keys share the secret bytes a scrub
// of either would zero.
func samePrivKeyMemory(a, b bifrost_crypto.PrivKey) bool {
	ka, kb := stdKeyBytes(a), stdKeyBytes(b)
	return len(ka) != 0 && len(kb) != 0 && &ka[0] == &kb[0]
}

// stdKeyBytes returns the secret bytes of an Ed25519 key, or nil for another
// key type.
func stdKeyBytes(priv bifrost_crypto.PrivKey) ed25519.PrivateKey {
	type ed25519StdKey interface {
		GetStdKey() ed25519.PrivateKey
	}
	if k, ok := priv.(ed25519StdKey); ok {
		return k.GetStdKey()
	}
	return nil
}
