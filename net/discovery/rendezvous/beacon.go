package rendezvous

import (
	"crypto/rand"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// Beacon is one advertised discovery record: the current token of one
// scope source and the sealed hint that matches its key.
type Beacon struct {
	// Token is the scope source's token for the current epoch.
	Token Token
	// Hint is the sender's payload sealed under the scope's hint subkey and
	// bound to Token.
	Hint []byte
}

// Advertise returns one beacon per live scope source, minted for the epoch at
// t with payload sealed into each hint under a fresh random nonce and bound
// to that beacon's token. The beacons carry no cleartext identity.
func (s *Set) Advertise(payload []byte, t time.Time) []Beacon {
	// Snapshot the table and mint one beacon per scope source.
	snap := s.snap.Load()
	if snap == nil {
		return nil
	}
	e := EpochAt(t)
	beacons := make([]Beacon, 0, len(snap.keys))
	for _, k := range snap.keys {
		// Draw a fully random nonce, since every member of the Space seals
		// under the same hint subkey, and seal the token-bound hint.
		token := TokenAt(k.Token, e)
		nonce := make([]byte, chacha20poly1305.NonceSize)
		if _, err := rand.Read(nonce); err != nil {
			continue
		}
		hint, err := SealHint(k.Hint, token, payload, nonce)
		if err != nil {
			continue
		}
		beacons = append(beacons, Beacon{Token: token, Hint: hint})
	}
	return beacons
}
