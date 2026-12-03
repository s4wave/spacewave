package crypto

import (
	"bytes"
	"crypto/rand"
	"testing"

	"github.com/cloudflare/circl/kem/xwing"
)

func TestMLDSA65RoundTrip(t *testing.T) {
	priv, pub, err := GenerateKeyPair(KeyType_MLDSA65, 0)
	if err != nil {
		t.Fatal(err)
	}
	if priv.Type() != KeyType_MLDSA65 || pub.Type() != KeyType_MLDSA65 {
		t.Fatalf("unexpected key types: priv=%v pub=%v", priv.Type(), pub.Type())
	}

	// Protobuf marshal/unmarshal round-trip.
	privBytes, err := MarshalPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pubBytes, err := MarshalPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	priv2, err := UnmarshalPrivateKey(privBytes)
	if err != nil {
		t.Fatal(err)
	}
	pub2, err := UnmarshalPublicKey(pubBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !priv.Equals(priv2) || !pub.Equals(pub2) || !priv2.GetPublic().Equals(pub) {
		t.Fatal("mldsa65 marshal round-trip mismatch")
	}

	// Sign, verify, and reject tampered messages.
	msg := []byte("spacewave mldsa65 test")
	sig, err := priv2.Sign(msg)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := pub2.Verify(msg, sig)
	if err != nil || !ok {
		t.Fatalf("verify failed: ok=%v err=%v", ok, err)
	}
	ok, err = pub2.Verify([]byte("tampered"), sig)
	if err != nil || ok {
		t.Fatalf("tampered message unexpectedly verified: ok=%v err=%v", ok, err)
	}
}

func TestXWingRoundTripAndCirclInterop(t *testing.T) {
	priv, pub, err := GenerateKemKeyPair(KemType_KemType_XWing)
	if err != nil {
		t.Fatal(err)
	}

	// Protobuf marshal/unmarshal round-trip.
	privBytes, err := MarshalDecapsulationKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pubBytes, err := MarshalEncapsulationKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	priv2, err := UnmarshalDecapsulationKey(privBytes)
	if err != nil {
		t.Fatal(err)
	}
	pub2, err := UnmarshalEncapsulationKey(pubBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !priv.Equals(priv2) || !pub.Equals(pub2) || !priv2.GetPublic().Equals(pub) {
		t.Fatal("xwing marshal round-trip mismatch")
	}

	// Encapsulate / decapsulate round-trip.
	ss1, ct, err := pub2.Encapsulate()
	if err != nil {
		t.Fatal(err)
	}
	ss2, err := priv2.Decapsulate(ct)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ss1, ss2) {
		t.Fatal("xwing shared secret mismatch")
	}

	// Cross-check wire interoperability with cloudflare/circl/kem/xwing.
	seed, err := priv.Raw()
	if err != nil {
		t.Fatal(err)
	}
	circlSK, circlPK := xwing.DeriveKeyPairPacked(seed)
	rawPK, err := pub.Raw()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rawPK, circlPK) {
		t.Fatal("xwing public key differs from circl/kem/xwing")
	}
	circlSS := xwing.Decapsulate(ct, circlSK)
	if !bytes.Equal(ss1, circlSS) {
		t.Fatal("xwing shared secret differs from circl/kem/xwing")
	}

	// And test encapsulating with circl and decapsulating with our stdlib implementation.
	circlSS2, circlCT, err := xwing.Encapsulate(circlPK, nil)
	if err != nil {
		t.Fatal(err)
	}
	ourSS2, err := priv.Decapsulate(circlCT)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(circlSS2, ourSS2) {
		t.Fatal("our decapsulate of circl ciphertext differed")
	}

	// Reject truncated ciphertext.
	if _, err := priv.Decapsulate(ct[:10]); err == nil {
		t.Fatal("expected error on truncated ciphertext")
	}
	_ = rand.Reader
}
