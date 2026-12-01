package envelope

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/s4wave/spacewave/net/util/blake3legacy"
	"github.com/zeebo/blake3"
)

var baseCryptoContext = "envelope 2026-02-08T00:00:00Z envelope crypto ctx v1."

// deriveEncKeyFromScalar derives a 32-byte encryption key from scalar bytes.
func deriveEncKeyFromScalar(scalarBytes []byte, envelopeID, context string) [32]byte {
	var key [32]byte
	ctx := buildKeyDerivationContext(envelopeID, context)
	blake3.DeriveKey(ctx, scalarBytes, key[:])
	return key
}

// buildKeyDerivationContext builds the BLAKE3 KDF context for key derivation.
// Uses length-prefixed fields to prevent context ambiguity.
func buildKeyDerivationContext(envelopeID, context string) string {
	// Begin the key derivation context with the envelope identity.
	var b strings.Builder
	b.WriteString(baseCryptoContext)
	b.WriteString("key_derivation ")
	b.WriteString(strconv.Itoa(len(envelopeID)))
	b.WriteByte(':')
	b.WriteString(envelopeID)

	// Append the caller context with its length to preserve field boundaries.
	b.WriteByte(' ')
	b.WriteString(strconv.Itoa(len(context)))
	b.WriteByte(':')
	b.WriteString(context)

	return b.String()
}

// buildGrantEncContext builds the encryption context for a grant ciphertext.
// Uses length-prefixed fields to prevent context ambiguity.
func buildGrantEncContext(envelopeID, context string, grantIndex int) string {
	// Begin the grant encryption context with the envelope identity.
	var b strings.Builder
	b.WriteString(baseCryptoContext)
	b.WriteString("grant_enc ")
	b.WriteString(strconv.Itoa(len(envelopeID)))
	b.WriteByte(':')
	b.WriteString(envelopeID)

	// Append the caller context with its length to preserve field boundaries.
	b.WriteByte(' ')
	b.WriteString(strconv.Itoa(len(context)))
	b.WriteByte(':')
	b.WriteString(context)

	// Bind the grant encryption context to its grant index.
	b.WriteByte(' ')
	b.WriteString(strconv.Itoa(grantIndex))

	return b.String()
}

// hashContext returns the BLAKE3 hash of a context string.
func hashContext(context string) []byte {
	h := blake3.Sum256([]byte(context))
	return h[:]
}

// contextHashMatches reports whether hash is the hash of context, either the
// BLAKE3 hash or the one GoScript v0.5.5 browser builds stored (see
// blake3legacy).
func contextHashMatches(hash []byte, context string) bool {
	if bytes.Equal(hash, hashContext(context)) {
		return true
	}
	legacy, ok := blake3legacy.Sum256([]byte(context))
	return ok && bytes.Equal(hash, legacy[:])
}
