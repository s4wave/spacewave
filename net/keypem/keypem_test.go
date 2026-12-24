package keypem

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

func TestMarshalAndParseIdentityPemPQRoundTrip(t *testing.T) {
	// Generate a fresh ML-DSA-65 + X-Wing PQ identity.
	sigPriv, kemPriv, bundle, wantID, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("GeneratePQIdentity: %v", err)
	}

	// Marshal to multi-block PEM and verify legacy ParsePrivKeyPem still reads the signing key.
	pemDat, err := MarshalIdentityPem(sigPriv, kemPriv, bundle)
	if err != nil {
		t.Fatalf("MarshalIdentityPem: %v", err)
	}
	legacySig, err := ParsePrivKeyPem(pemDat)
	if err != nil {
		t.Fatalf("legacy ParsePrivKeyPem: %v", err)
	}
	if !legacySig.Equals(sigPriv) {
		t.Fatal("legacy ParsePrivKeyPem returned mismatched signing key")
	}

	// ParseIdentityPem recovers signing key, KEM private key, and verified bundle.
	gotSig, gotKem, gotBundle, err := ParseIdentityPem(pemDat)
	if err != nil {
		t.Fatalf("ParseIdentityPem: %v", err)
	}
	if !gotSig.Equals(sigPriv) {
		t.Fatal("signing key mismatch after round-trip")
	}
	if gotKem == nil || !gotKem.Equals(kemPriv) {
		t.Fatal("KEM private key mismatch after round-trip")
	}
	if gotBundle == nil || !gotBundle.EqualVT(bundle) {
		t.Fatal("PeerKeyBundle mismatch after round-trip")
	}
	gotID, err := peer.IDFromBundle(gotBundle)
	if err != nil || gotID != wantID {
		t.Fatalf("bundle peer ID = %s (err=%v), want %s", gotID, err, wantID)
	}

	// ParseIdentityPrivKeyPem returns the key whose peer ID is the identity's.
	identity, err := ParseIdentityPrivKeyPem(pemDat)
	if err != nil {
		t.Fatalf("ParseIdentityPrivKeyPem: %v", err)
	}
	if got, err := peer.IDFromPrivateKey(identity); err != nil || got != wantID {
		t.Fatalf("identity key peer ID = %s (err=%v), want %s", got, err, wantID)
	}

	// Legacy single-block Ed25519 PEM parses cleanly with nil KEM and bundle.
	edPriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPem, err := MarshalPrivKeyPem(edPriv)
	if err != nil {
		t.Fatal(err)
	}
	gotEd, gotEdKem, gotEdBundle, err := ParseIdentityPem(edPem)
	if err != nil {
		t.Fatalf("ParseIdentityPem on legacy Ed25519 PEM: %v", err)
	}
	if !gotEd.Equals(edPriv) || gotEdKem != nil || gotEdBundle != nil {
		t.Fatal("unexpected fields parsed from legacy Ed25519 PEM")
	}
}
