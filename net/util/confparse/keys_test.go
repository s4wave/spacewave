package confparse

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// TestParseKeys tests parsing public and private key pems.
func TestParseKeys(t *testing.T) {
	testKeyTypes(t, testParseKeys)
}

func testParseKeys(t *testing.T, keyPriv crypto.PrivKey, keyPub crypto.PubKey) {
	// Encode the private key as a base58 configuration value.
	privStr, err := MarshalPrivateKey(keyPriv)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Logf("private key: %s", privStr)

	// Encode the public key as a base58 configuration value.
	pubStr, err := MarshalPublicKey(keyPub)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Logf("public key: %s", pubStr)

	// Parse the encoded private key.
	privOut, err := ParsePrivateKey(privStr)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify the private-key round trip preserves the key.
	if !privOut.Equals(keyPriv) {
		t.Fail()
	}

	// Parse the encoded public key.
	pubOut, err := ParsePublicKey(pubStr)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify the public-key round trip preserves the key.
	if !pubOut.Equals(keyPub) {
		t.Fail()
	}

	// Derive the peer identity from the parsed public key.
	id, err := peer.IDFromPublicKey(pubOut)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Logf("peer id: %v", id.String())
}

func testKeyTypes(t *testing.T, testFunc func(*testing.T, crypto.PrivKey, crypto.PubKey)) {
	t.Run("Ed25519", func(t *testing.T) {
		priv, pub, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		testFunc(t, priv, pub)
	})
}

// TestParseBundlePrivKey verifies that MarshalPrivateKey and ParsePrivateKey
// preserve a post-quantum PeerKeyBundle and KEM private key through PEM.
func TestParseBundlePrivKey(t *testing.T) {
	// Generate and wrap a post-quantum identity.
	sigPriv, kemPriv, bundle, wantID, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("GeneratePQIdentity: %v", err)
	}
	wrapped := peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle)

	// Round-trip through MarshalPrivateKey and ParsePrivateKey.
	encoded, err := MarshalPrivateKey(wrapped)
	if err != nil {
		t.Fatalf("MarshalPrivateKey: %v", err)
	}
	parsed, err := ParsePrivateKey(encoded)
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}

	// Verify the bundle wrapper, key equality, and peer ID survive intact.
	if !parsed.Equals(wrapped) {
		t.Fatal("parsed key does not equal wrapped BundlePrivKey")
	}
	bpk, ok := parsed.(peer.BundlePrivKey)
	if !ok || bpk.GetKeyBundle().SizeVT() == 0 || bpk.GetKemPrivKey() == nil {
		t.Fatalf("parsed key lost BundlePrivKey material: %T", parsed)
	}
	gotID, err := peer.IDFromPrivateKey(parsed)
	if err != nil || gotID != wantID {
		t.Fatalf("IDFromPrivateKey = (%s, %v), want %s", gotID, err, wantID)
	}
}
