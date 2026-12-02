package rendezvous

import (
	"crypto/rand"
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
// t with the sender's peer ID sealed into each hint under a fresh random
// nonce. The beacons carry no cleartext identity.
func (s *Set) Advertise(peerID []byte, t time.Time) []Beacon {
	// Snapshot the table and mint one beacon per scope key.
	snap := s.snap.Load()
	e := EpochAt(t)
	beacons := make([]Beacon, 0, len(snap.keys))
	for _, key := range snap.keys {
		// Seal the peer ID hint under a fresh random nonce.
		nonce := make([]byte, chacha20poly1305.NonceSize)
		if _, err := rand.Read(nonce); err != nil {
			continue
		}
		hint, err := SealHint(key, peerID, nonce)
		if err != nil {
			continue
		}
		beacons = append(beacons, Beacon{Token: TokenAt(key, e), Hint: hint})
	}
	return beacons
}
