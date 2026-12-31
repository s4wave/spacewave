package duetbridge

import (
	"slices"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	// keyLifetime is how long an approved key stays paired.
	keyLifetime = 30 * 24 * time.Hour
	// maxPairedKeys bounds the keys paired at one time.
	maxPairedKeys = 8
)

// errTooManyKeys reports that no further key can be paired.
var errTooManyKeys = errors.Errorf("%d keys are paired already, so revoke one first", maxPairedKeys)

// pairedKey is a client key the admin approved.
type pairedKey struct {
	// peer names the key.
	peer peer.ID
	// pairedAt is when the admin approved it.
	pairedAt time.Time
	// expiresAt is when it stops working.
	expiresAt time.Time
}

// keyStore holds the paired keys and saves each change.
type keyStore struct {
	// path is the state file.
	path string
	// clock returns the current time.
	clock func() time.Time
	// bcast guards keys and wakes requests that wait on a key being revoked.
	bcast broadcast.Broadcast
	// keys is ordered by the time of approval.
	keys []pairedKey
}

// openKeyStore loads the paired keys saved at path.
func openKeyStore(path string, clock func() time.Time) (*keyStore, error) {
	// Read the saved list.
	s := &keyStore{path: path, clock: clock}
	v, err := readState(path)
	if err != nil {
		return nil, err
	}

	// Decode each key, refusing a damaged entry.
	for _, item := range v.GetArray("keys") {
		id, err := peer.IDB58Decode(duetmail.String(item, "peer_id"))
		if err != nil {
			return nil, errors.Wrapf(err, "read %s", path)
		}
		s.keys = append(s.keys, pairedKey{
			peer:      id,
			pairedAt:  time.Unix(item.GetInt64("paired_at"), 0),
			expiresAt: time.Unix(item.GetInt64("expires_at"), 0),
		})
	}
	return s, nil
}

// get returns the paired key of id, whether it is still valid, and a channel
// that closes when the paired keys change.
func (s *keyStore) get(id peer.ID) (key pairedKey, ok bool, changed <-chan struct{}) {
	// Look the key up and subscribe under one lock, so no change is missed.
	locked := s.bcast.Lock()
	defer locked.Unlock()
	changed = locked.WaitCh()
	i := slices.IndexFunc(s.keys, func(k pairedKey) bool { return k.peer == id })
	if i < 0 || !s.clock().Before(s.keys[i].expiresAt) {
		return pairedKey{}, false, changed
	}
	return s.keys[i], true, changed
}

// list returns the valid keys, oldest approval first.
func (s *keyStore) list() []pairedKey {
	locked := s.bcast.Lock()
	defer locked.Unlock()
	return s.validLocked("")
}

// add pairs id for keyLifetime, replacing an earlier approval of the same key.
func (s *keyStore) add(id peer.ID) error {
	// Drop expired keys and any earlier approval before counting.
	locked := s.bcast.Lock()
	defer locked.Unlock()
	keys := s.validLocked(id)
	if len(keys) >= maxPairedKeys {
		return errTooManyKeys
	}

	// Save the list with the new key.
	now := s.clock()
	keys = append(keys, pairedKey{peer: id, pairedAt: now, expiresAt: now.Add(keyLifetime)})
	return s.replaceLocked(&locked, keys)
}

// revoke removes id and reports whether it was paired.
func (s *keyStore) revoke(id peer.ID) (bool, error) {
	// Save the list without the key, then wake the requests it has waiting.
	locked := s.bcast.Lock()
	defer locked.Unlock()
	found := slices.ContainsFunc(s.keys, func(k pairedKey) bool { return k.peer == id })
	return found, s.replaceLocked(&locked, s.validLocked(id))
}

// validLocked returns the keys that have not expired, without the key of drop.
func (s *keyStore) validLocked(drop peer.ID) []pairedKey {
	now := s.clock()
	return slices.DeleteFunc(slices.Clone(s.keys), func(k pairedKey) bool {
		return k.peer == drop || !now.Before(k.expiresAt)
	})
}

// replaceLocked saves keys and then uses them. A failed write changes nothing.
func (s *keyStore) replaceLocked(locked *broadcast.Locked, keys []pairedKey) error {
	// Encode the list.
	var arena fastjson.Arena
	list := arena.NewArray()
	for i, k := range keys {
		item := arena.NewObject()
		item.Set("peer_id", arena.NewString(k.peer.String()))
		item.Set("paired_at", newInt64(&arena, k.pairedAt.Unix()))
		item.Set("expires_at", newInt64(&arena, k.expiresAt.Unix()))
		list.SetArrayItem(i, item)
	}
	obj := arena.NewObject()
	obj.Set("keys", list)

	// Save it, then let every waiting request check its key again.
	if err := writeState(s.path, obj); err != nil {
		return errors.Wrap(err, "save paired keys")
	}
	s.keys = keys
	locked.Broadcast()
	return nil
}
