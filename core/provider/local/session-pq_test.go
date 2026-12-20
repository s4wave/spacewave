package provider_local

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
)

// TestLocalSessionPQKeysDefaultOn verifies that new local sessions generate
// ML-DSA-65 + X-Wing PQ identities by default with unified session and
// transport peer IDs that keep the full identity across PEM marshaling, and
// that SPACEWAVE_PQ_DEFAULT_KEYS=0 opts back into legacy Ed25519 keys.
func TestLocalSessionPQKeysDefaultOn(t *testing.T) {
	// Bound the test lifetime.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// The GoScript package init selects legacy keys for this package's tests.
	// Clear the variable so this half still checks the unset default here.
	t.Setenv("SPACEWAVE_PQ_DEFAULT_KEYS", "")

	// A default local session mounts with ML-DSA-65 + PeerKeyBundle.
	_, _, acc, sess, release := setupProviderAndSessionInternal(ctx, t)
	defer release()
	priv := sess.GetPrivKey()
	if priv.Type() != crypto.KeyType_MLDSA65 {
		t.Fatalf("default local session key type = %v, want MLDSA65", priv.Type())
	}
	bpk, ok := priv.(peer.BundlePrivKey)
	if !ok || bpk.GetKeyBundle() == nil || bpk.GetKemPrivKey() == nil {
		t.Fatalf("PQ local session key missing PQ BundlePrivKey components")
	}

	// Confirm the session, transport, and PEM round-trip all derive the same bundle ID.
	if err := acc.EnsureConfiguredSessionTransport(ctx, priv); err != nil {
		t.Fatalf("EnsureConfiguredSessionTransport: %v", err)
	}
	if got := acc.GetSessionTransport().GetPeerID(); got != sess.GetPeerId() {
		t.Fatalf("transport peer ID = %s, want session peer ID %s", got, sess.GetPeerId())
	}
	pemBytes, err := keypem.MarshalPrivKeyPem(priv)
	if err != nil {
		t.Fatalf("MarshalPrivKeyPem: %v", err)
	}
	parsedSig, parsedKem, parsedBundle, err := keypem.ParseIdentityPem(pemBytes)
	if err != nil || parsedSig == nil || parsedKem == nil || parsedBundle == nil {
		t.Fatalf("ParseIdentityPem failed to recover PQ identity: err=%v", err)
	}
	parsedID, err := peer.IDFromBundle(parsedBundle)
	if err != nil || parsedID != sess.GetPeerId() {
		t.Fatalf("parsed bundle peer ID = %s, want %s (err=%v)", parsedID, sess.GetPeerId(), err)
	}

	// SPACEWAVE_PQ_DEFAULT_KEYS=0 opts out to a legacy Ed25519 identity.
	t.Setenv("SPACEWAVE_PQ_DEFAULT_KEYS", "0")
	_, _, _, legacySess, releaseLegacy := setupProviderAndSessionInternal(ctx, t)
	defer releaseLegacy()
	if got := legacySess.GetPrivKey().Type(); got != crypto.KeyType_Ed25519 {
		t.Fatalf("SPACEWAVE_PQ_DEFAULT_KEYS=0 key type = %v, want Ed25519", got)
	}
}
