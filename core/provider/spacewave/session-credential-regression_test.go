package provider_spacewave

import (
	"bytes"
	"crypto/rand"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
)

// TestSessionCredentialEqualsDoesNotScrubPublicKey verifies that comparing a
// SessionCredential against a public key or private key never corrupts the
// other key's internal bytes.
func TestSessionCredentialEqualsDoesNotScrubPublicKey(t *testing.T) {
	// Generate an Ed25519 keypair and snapshot its raw public and private bytes.
	priv, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubRawBefore, err := pub.Raw()
	if err != nil {
		t.Fatal(err)
	}
	pubBefore := slices.Clone(pubRawBefore)
	privRawBefore, err := priv.Raw()
	if err != nil {
		t.Fatal(err)
	}
	privBefore := slices.Clone(privRawBefore)

	// Compare the credential against priv.GetPublic() and confirm it stays intact.
	cred := newSessionCredential(t.Context(), priv)
	if cred.Equals(priv.GetPublic()) {
		t.Fatal("SessionCredential.Equals returned true for a public key")
	}
	pubRawAfter, err := priv.GetPublic().Raw()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pubRawAfter, pubBefore) {
		t.Fatalf("public key bytes corrupted by Equals: got %x, want %x", pubRawAfter, pubBefore)
	}

	// Confirm the live private key is also intact and equals the credential.
	if !cred.Equals(priv) {
		t.Fatal("SessionCredential.Equals returned false for its own private key")
	}
	privRawAfter, err := priv.Raw()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(privRawAfter, privBefore) {
		t.Fatalf("private key bytes corrupted by Equals: got %x, want %x", privRawAfter, privBefore)
	}
	if cred.Equals(nil) {
		t.Fatal("SessionCredential.Equals returned true for nil")
	}
}
