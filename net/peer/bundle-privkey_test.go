package peer

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
)

// TestBundlePrivKeyIdentityAndSignature verifies that a wrapped PQ identity
// derives IDFromBundle across IDFromPrivateKey, MatchesPrivateKey, and
// Signature verification while rejecting mismatched bundles.
func TestBundlePrivKeyIdentityAndSignature(t *testing.T) {
	// Generate a PQ identity and wrap its signing key with its KEM key and bundle.
	sigPriv, kemPriv, bundle, bundleID, err := GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("GeneratePQIdentity: %v", err)
	}
	wrapped := WrapBundlePrivKey(sigPriv, kemPriv, bundle)

	// Verify peer ID derivation and matching agree with IDFromBundle.
	gotID, err := IDFromPrivateKey(wrapped)
	if err != nil {
		t.Fatalf("IDFromPrivateKey: %v", err)
	}
	if gotID != bundleID {
		t.Fatalf("IDFromPrivateKey = %s, want %s", gotID, bundleID)
	}
	if !bundleID.MatchesPrivateKey(wrapped) {
		t.Fatal("MatchesPrivateKey returned false for wrapped PQ identity")
	}
	parsedID, err := ParsePeerID(bundleID.String())
	if err != nil || parsedID != bundleID {
		t.Fatalf("ParsePeerID(%s) = (%s, %v), want %s", bundleID, parsedID, err, bundleID)
	}

	// Sign a payload and confirm Signature carries KeyBundle and verifies as bundleID.
	sig, err := NewSignature("test-pq-sig", wrapped, hash.HashType_HashType_SHA256, []byte("hello pq"), true)
	if err != nil {
		t.Fatalf("NewSignature: %v", err)
	}
	if err := sig.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	signerID, err := sig.Verify("test-pq-sig", []byte("hello pq"))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if signerID != bundleID {
		t.Fatalf("Verify signer = %s, want %s", signerID, bundleID)
	}

	// Reject a signature whose KeyBundle belongs to a different identity.
	_, _, otherBundle, _, err := GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("GeneratePQIdentity(other): %v", err)
	}
	tampered := sig.CloneVT()
	tampered.KeyBundle = otherBundle
	if err := tampered.Validate(); err == nil {
		t.Fatal("expected Validate to reject mismatched KeyBundle")
	}
	if _, err := tampered.Verify("test-pq-sig", []byte("hello pq")); err == nil {
		t.Fatal("expected Verify to reject mismatched KeyBundle")
	}

	// Confirm SignedMsg and ResolveSignatureSignerKey verify wrapped PQ identities.
	signedMsg, err := NewSignedMsg("test-pq-msg", wrapped, hash.HashType_HashType_SHA256, []byte("payload"))
	if err != nil {
		t.Fatalf("NewSignedMsg: %v", err)
	}
	msgPub, msgID, err := signedMsg.ExtractAndVerify("test-pq-msg")
	if err != nil || msgID != bundleID || !msgPub.Equals(sigPriv.GetPublic()) {
		t.Fatalf("SignedMsg.ExtractAndVerify = (%v, %s, %v), want %s", msgPub, msgID, err, bundleID)
	}
	resolvedPub, err := ResolveSignatureSignerKey(sig, bundleID, nil)
	if err != nil || !resolvedPub.Equals(sigPriv.GetPublic()) {
		t.Fatalf("ResolveSignatureSignerKey = (%v, %v), want signing pubkey", resolvedPub, err)
	}

	// Confirm Equals rejects unwrapped keys and different KEM bundles.
	if wrapped.Equals(sigPriv) {
		t.Fatal("wrapped BundlePrivKey must not equal unwrapped signing key")
	}
	otherKemPriv, otherKemPub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateXWingKey: %v", err)
	}
	altBundle, err := NewPeerKeyBundle(sigPriv, otherKemPub)
	if err != nil {
		t.Fatalf("NewPeerKeyBundle: %v", err)
	}
	if wrapped.Equals(WrapBundlePrivKey(sigPriv, otherKemPriv, altBundle)) {
		t.Fatal("wrapped BundlePrivKey must not equal a key with a different KEM bundle")
	}

	// Confirm WrapBundlePrivKey with nil bundle returns the unwrapped key unchanged.
	edPriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateEd25519Key: %v", err)
	}
	if got := WrapBundlePrivKey(edPriv, nil, nil); !got.Equals(edPriv) {
		t.Fatal("WrapBundlePrivKey with nil bundle altered legacy key")
	}
}
