package rendezvous

import (
	"crypto/rand"
	"encoding/binary"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// Beacon is one advertised discovery record: the current token of one
// scope source and the sealed peer ID hint that matches its key.
type Beacon struct {
	// Token is the scope source's token for the current epoch.
	Token Token
	// Hint is the sender's peer ID sealed under the scope's discovery key.
	Hint []byte
}

// Advertise returns one beacon per live scope source, minted for the epoch at
// t with payload sealed into each hint under a fresh epoch || random4 nonce
// and bound to that beacon's token in the AEAD associated data. The beacons
// carry no cleartext identity.
func (s *Set) Advertise(payload []byte, t time.Time) []Beacon {
	// Snapshot the table and mint one beacon per scope key.
	snap := s.snap.Load()
	if snap == nil {
		return nil
	}
	e := EpochAt(t)
	beacons := make([]Beacon, 0, len(snap.keys))
	for _, key := range snap.keys {
		// Build a 12-byte epoch || random4 nonce and seal the token-bound hint.
		token := TokenAt(key, e)
		nonce := make([]byte, chacha20poly1305.NonceSize)
		binary.BigEndian.PutUint64(nonce[:8], e)
		if _, err := rand.Read(nonce[8:]); err != nil {
			continue
		}
		hint, err := SealHintForToken(key, token, payload, nonce, true)
		if err != nil {
			continue
		}
		beacons = append(beacons, Beacon{Token: token, Hint: hint})
	}
	return beacons
}
