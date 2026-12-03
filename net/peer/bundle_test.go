package peer

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
)

func TestPeerKeyBundleAndKeyResolver(t *testing.T) {
	sigPriv, sigPub, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kemPriv, kemPub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	bundle, err := NewPeerKeyBundle(sigPriv, kemPub)
	if err != nil {
		t.Fatal(err)
	}
	id, err := IDFromBundle(bundle)
	if err != nil {
		t.Fatal(err)
	}
	// SHA-256 multihash is 2 header bytes (0x12, 0x20) + 32 digest bytes = 34 bytes.
	if len(id) != 34 {
		t.Fatalf("hash-based peer.ID raw len = %d, want 34", len(id))
	}
	if err := id.Validate(); err != nil {
		t.Fatalf("id.Validate() failed: %v", err)
	}
	if !id.MatchesBundle(bundle) {
		t.Fatal("id.MatchesBundle returned false for its own bundle")
	}

	// Adversarial check: tampering with KemKey must fail Verify and MatchesBundle.
	tampered := bundle.CloneVT()
	tampered.KemKey.Data[0] ^= 0xff
	if _, _, err := tampered.Verify(); err == nil {
		t.Fatal("expected tampered bundle to fail Verify")
	}
	if id.MatchesBundle(tampered) {
		t.Fatal("expected tampered bundle to fail MatchesBundle")
	}

	// MemoryKeyResolver registers once and resolves both signing and KEM keys.
	resolver := NewMemoryKeyResolver()
	regID, err := resolver.RegisterBundle(bundle)
	if err != nil || regID != id {
		t.Fatalf("RegisterBundle: id=%v err=%v", regID, err)
	}
	gotSig, err := resolver.ResolveSigningKey(id)
	if err != nil || !gotSig.Equals(sigPub) {
		t.Fatalf("ResolveSigningKey mismatch: err=%v", err)
	}
	gotKem, err := resolver.ResolveKEMKey(id)
	if err != nil || !gotKem.Equals(kemPub) {
		t.Fatalf("ResolveKEMKey mismatch: err=%v", err)
	}
	ss1, ct, err := gotKem.Encapsulate()
	if err != nil {
		t.Fatal(err)
	}
	ss2, err := kemPriv.Decapsulate(ct)
	if err != nil || string(ss1) != string(ss2) {
		t.Fatalf("resolved kem round-trip failed: err=%v", err)
	}

	// Legacy Ed25519 IDENTITY peer ID fallback still resolves signing keys.
	edPriv, edPub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edID, err := IDFromPrivateKey(edPriv)
	if err != nil {
		t.Fatal(err)
	}
	gotEd, err := resolver.ResolveSigningKey(edID)
	if err != nil || !gotEd.Equals(edPub) {
		t.Fatalf("legacy Ed25519 ResolveSigningKey failed: err=%v", err)
	}
}

func TestSignedMsgMLDSA65(t *testing.T) {
	priv, pub, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := NewSignedMsg("test mldsa65 signed-msg", priv, hash.HashType_HashType_SHA256, []byte("hello pq"))
	if err != nil {
		t.Fatal(err)
	}
	gotPub, gotID, err := msg.ExtractAndVerify("test mldsa65 signed-msg")
	if err != nil {
		t.Fatalf("ExtractAndVerify failed: %v", err)
	}
	if !gotPub.Equals(pub) {
		t.Fatal("extracted pubkey mismatch")
	}
	wantID, err := IDFromPublicKey(pub)
	if err != nil || gotID != wantID {
		t.Fatalf("peer ID mismatch: got %v want %v", gotID, wantID)
	}
}

func TestSealToKeyXWing(t *testing.T) {
	decKey, encKey, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherDecKey, _, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	plaintext := []byte("32-byte-space-transform-key-material")
	ct, err := SealToKey(encKey, "sobject grant v1", plaintext)
	if err != nil {
		t.Fatal(err)
	}

	got, err := OpenWithKey(decKey, "sobject grant v1", ct)
	if err != nil {
		t.Fatalf("OpenWithKey failed: %v", err)
	}
	if string(got) != string(plaintext) {
		t.Fatalf("plaintext mismatch: got %q want %q", got, plaintext)
	}

	// Wrong context must fail authentication.
	if _, err := OpenWithKey(decKey, "wrong context", ct); err == nil {
		t.Fatal("expected wrong context to fail OpenWithKey")
	}

	// Wrong private key must fail authentication.
	if _, err := OpenWithKey(otherDecKey, "sobject grant v1", ct); err == nil {
		t.Fatal("expected wrong private key to fail OpenWithKey")
	}

	// Tampering with the KEM ciphertext (covered by AAD and KDF) must fail.
	tampered := append([]byte(nil), ct...)
	tampered[10] ^= 0x01
	if _, err := OpenWithKey(decKey, "sobject grant v1", tampered); err == nil {
		t.Fatal("expected tampered ciphertext to fail OpenWithKey")
	}
}
