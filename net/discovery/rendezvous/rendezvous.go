// Package rendezvous derives the rotating private tokens two Spacewave
// peers match on before they open any socket, and seals the sender's peer ID
// so a matching member reads it without leaking cleartext identity to a
// passive listener.
//
// Tokens derive from keys the peers already share: each mounted Space's
// current key-epoch encryption key and the Account settings object's key.
// HKDF-SHA256 expands each source key into two domain-separated subkeys, so
// no key serves two primitives: the token key, where the 8-byte token for
// epoch e is the first 8 bytes of HMAC-SHA256(tokenKey, tokenContext ||
// uint64_be(e)), and the hint key, which seals the sender's hint with
// ChaCha20-Poly1305 bound to that token. A receiver accepts [epoch-1, epoch,
// epoch+1] to cover clock skew, publishing all three.
package rendezvous

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// hkdfInfo separates the rendezvous key derivation from every other use of
// the source key. v2 split the single v1 discovery key into the token and
// hint subkeys; peers on v1 and v2 never match each other's tokens.
const hkdfInfo = "spacewave/nearby-rendezvous/v2"

// tokenPrefix separates the token HMAC and the hint AEAD associated data
// from every other use of their subkeys.
const tokenPrefix = "spacewave/rendezvous"

// TokenSize is the length of one rotating discovery token in bytes.
const TokenSize = 8

// EpochDur is how long one token epoch lasts.
var EpochDur = 5 * time.Minute

// tokenPrefixBytes avoids per-call string-to-slice conversion in HMAC writes.
var tokenPrefixBytes = []byte(tokenPrefix)

// Token is one rotating discovery token.
type Token [TokenSize]byte

// Keys holds the two subkeys one source key derives. Each serves exactly one
// primitive.
type Keys struct {
	// Token keys the rotating token HMAC.
	Token []byte
	// Hint keys the token-bound hint AEAD.
	Hint []byte
}

// DeriveKeys expands a source symmetric key, such as a Space's current
// key-epoch block-encryption key or the Account settings object's key, into
// its token and hint subkeys. The result reveals neither the source key's
// value nor the source's identity.
func DeriveKeys(srcKey []byte) (Keys, error) {
	// Require a source key long enough to carry real entropy.
	if len(srcKey) < 16 {
		return Keys{}, errors.New("rendezvous source key is too short")
	}

	// Read both subkeys from one RFC 5869 HKDF-SHA256 stream with zero salt,
	// so each carries distinct key material.
	out := make([]byte, 2*chacha20poly1305.KeySize)
	if _, err := io.ReadFull(hkdf.New(sha256.New, srcKey, nil, []byte(hkdfInfo)), out); err != nil {
		return Keys{}, errors.Wrap(err, "derive rendezvous keys")
	}
	return Keys{Token: out[:chacha20poly1305.KeySize], Hint: out[chacha20poly1305.KeySize:]}, nil
}

// TokenAt returns the rotating token for epoch e under the token subkey.
func TokenAt(tokenKey []byte, e uint64) Token {
	// HMAC the token context and the big-endian epoch, keeping 8 bytes.
	mac := hmac.New(sha256.New, tokenKey)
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

// SealHint encrypts payload under the hint subkey with nonce, binding token
// into the AEAD associated data so a captured hint opens beside no other
// token, of another epoch or another scope. nonce must be 12 random bytes:
// every member of a Space seals under the same hint key. The result is the
// nonce followed by the sealed payload, fitting an mDNS TXT record and a
// Wi-Fi Aware service info field.
func SealHint(hintKey []byte, token Token, payload []byte, nonce []byte) ([]byte, error) {
	// Build the AEAD for the hint subkey.
	c, err := chacha20poly1305.New(hintKey)
	if err != nil {
		return nil, err
	}

	// Prepend the nonce to the payload sealed under the token-bound AAD.
	aad := hintAAD(token)
	return c.Seal(nonce, nonce, payload, aad[:]), nil
}

// OpenHint decrypts a hint SealHint sealed under hintKey for token. It
// reports false for a hint that is truncated, forged, or minted beside
// another token.
func OpenHint(hintKey []byte, token Token, hint []byte) ([]byte, bool) {
	// Split the nonce from the sealed payload, refusing a hint too short to
	// carry both.
	c, err := chacha20poly1305.New(hintKey)
	if err != nil || len(hint) < c.NonceSize()+c.Overhead()+1 {
		return nil, false
	}
	nonce, sealed := hint[:c.NonceSize()], hint[c.NonceSize():]

	// Open the payload under the same token-bound AAD.
	aad := hintAAD(token)
	payload, err := c.Open(nil, nonce, sealed, aad[:])
	if err != nil {
		return nil, false
	}
	return payload, true
}

// hintAAD returns the hint's associated data: the token context and token.
func hintAAD(token Token) [len(tokenPrefix) + TokenSize]byte {
	var aad [len(tokenPrefix) + TokenSize]byte
	copy(aad[:], tokenPrefixBytes)
	copy(aad[len(tokenPrefix):], token[:])
	return aad
}
