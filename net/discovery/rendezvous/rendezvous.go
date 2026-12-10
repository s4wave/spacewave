// Package rendezvous derives the rotating private tokens two Spacewave
// peers match on before they open any socket, and seals the sender's peer ID
// so a matching member reads it without leaking cleartext identity to a
// passive listener.
//
// Tokens derive from keys the peers already share: each mounted Space's
// current key-epoch encryption key and the Account settings object's key.
// A 32-byte domain-separated discovery key comes from each source key via
// HKDF-SHA256, and the 8-byte token for epoch e is the first 8 bytes of
// HMAC-SHA256(discoveryKey, tokenContext || uint64_be(e)). A receiver accepts
// [epoch-1, epoch, epoch+1] to cover clock skew, publishing all three.
package rendezvous

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/crypto/chacha20poly1305"
)

// hkdfInfo separates the rendezvous key derivation from every other use of
// the source key.
const hkdfInfo = "spacewave/nearby-rendezvous/v1"

// tokenPrefix separates the token HMAC from every other use of the discovery
// key.
const tokenPrefix = "spacewave/rendezvous"

// TokenSize is the length of one rotating discovery token in bytes.
const TokenSize = 8

// EpochDur is how long one token epoch lasts.
var EpochDur = 5 * time.Minute

var (
	// hkdfZeroSalt is the RFC 5869 default all-zero salt for HKDF-SHA256.
	hkdfZeroSalt = make([]byte, sha256.Size)
	// hkdfInfoBlock is hkdfInfo followed by the single-block counter 0x01.
	hkdfInfoBlock = append([]byte(hkdfInfo), 1)
	// tokenPrefixBytes avoids per-call string-to-slice conversion in HMAC writes.
	tokenPrefixBytes = []byte(tokenPrefix)
)

// Token is one rotating discovery token.
type Token [TokenSize]byte

// DeriveKey returns the 32-byte domain-separated discovery key for a source
// symmetric key, such as a Space's current key-epoch block-encryption key
// or the Account settings object's key. The result never reveals the source
// key's value or the source's identity.
func DeriveKey(srcKey []byte) ([]byte, error) {
	// Require a source key long enough to carry real entropy.
	if len(srcKey) < 16 {
		return nil, errors.New("rendezvous source key is too short")
	}

	// RFC 5869 HKDF-SHA256 Extract with zero salt: PRK = HMAC(0^32, srcKey).
	var prkBuf [sha256.Size]byte
	extract := hmac.New(sha256.New, hkdfZeroSalt)
	_, _ = extract.Write(srcKey)
	prk := extract.Sum(prkBuf[:0])

	// RFC 5869 HKDF-SHA256 Expand (1 block = 32 bytes): OKM = HMAC(PRK, info || 0x01).
	out := make([]byte, 0, chacha20poly1305.KeySize)
	expand := hmac.New(sha256.New, prk)
	_, _ = expand.Write(hkdfInfoBlock)
	return expand.Sum(out), nil
}

// TokenAt returns the rotating token for epoch e under discoveryKey.
func TokenAt(discoveryKey []byte, e uint64) Token {
	// HMAC the token context and the big-endian epoch, keeping 8 bytes.
	mac := hmac.New(sha256.New, discoveryKey)
	_, _ = mac.Write(tokenPrefixBytes)
	var epoch [8]byte
	binary.BigEndian.PutUint64(epoch[:], e)
	_, _ = mac.Write(epoch[:])

	// Truncate the digest into one token using a stack buffer.
	var sum [sha256.Size]byte
	var token Token
	copy(token[:], mac.Sum(sum[:0])[:TokenSize])
	return token
}

// EpochAt returns the token epoch containing t.
func EpochAt(t time.Time) uint64 {
	return uint64(t.Unix()) / uint64(int64(EpochDur/time.Second)) //nolint:gosec // epoch fits.
}

// Scope identifies the source a token derives from.
type Scope string

const (
	// ScopeAccount marks a token derived from the Account settings key.
	ScopeAccount Scope = "account"
	// ScopeSpace marks a token derived from one Space's key-epoch key.
	ScopeSpace Scope = "space"
)

// SealHint encrypts peerID under discoveryKey with the given random nonce.
// The 12-byte nonce must carry at least 4 random bytes to keep hints
// non-repeating. The result is ~54 bytes, fitting an mDNS TXT record and a
// Wi-Fi Aware service info field.
func SealHint(discoveryKey []byte, peerID []byte, nonce []byte) ([]byte, error) {
	return SealHintForToken(discoveryKey, Token{}, peerID, nonce, false)
}

// SealHintForToken encrypts payload under discoveryKey with nonce. When
// bindToken is true, token is bound into the AEAD associated data so a
// captured hint cannot be replayed under another epoch's token.
func SealHintForToken(discoveryKey []byte, token Token, payload []byte, nonce []byte, bindToken bool) ([]byte, error) {
	// Build the AEAD for the discovery key.
	c, err := chacha20poly1305.New(discoveryKey)
	if err != nil {
		return nil, err
	}

	// Prepend the nonce to the sealed payload, binding token into AAD when requested.
	aad := tokenPrefixBytes
	if bindToken {
		var aadBuf [len(tokenPrefix) + TokenSize]byte
		copy(aadBuf[:], tokenPrefixBytes)
		copy(aadBuf[len(tokenPrefix):], token[:])
		aad = aadBuf[:]
	}
	return c.Seal(nonce, nonce, payload, aad), nil
}
