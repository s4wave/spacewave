package peer

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
)

// countingPubKey counts the signatures it verifies.
type countingPubKey struct {
	crypto.PubKey

	// n is the number of Verify calls.
	n *int
}

// Verify counts the call and checks the signature.
func (k countingPubKey) Verify(data, sig []byte) (bool, error) {
	*k.n++
	return k.PubKey.Verify(data, sig)
}

// Equals compares the wrapped key.
func (k countingPubKey) Equals(other crypto.Key) bool {
	if o, ok := other.(countingPubKey); ok {
		other = o.PubKey
	}
	return k.PubKey.Equals(other)
}

// TestBundleIsVerifiedOnce checks that no operation verifies the ML-DSA-65
// signature of one key bundle twice.
func TestBundleIsVerifiedOnce(t *testing.T) {
	// Sign a message as a post-quantum peer.
	sigPriv, kemPriv, bundle, id, err := GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := NewSignedMsg("test", WrapBundlePrivKey(sigPriv, kemPriv, bundle), hash.HashType_HashType_SHA256, []byte("data"))
	if err != nil {
		t.Fatal(err)
	}

	// Count the signatures that decoded ML-DSA-65 keys verify.
	var n int
	decode := crypto.PubKeyUnmarshallers[crypto.KeyType_MLDSA65]
	crypto.PubKeyUnmarshallers[crypto.KeyType_MLDSA65] = func(data []byte) (crypto.PubKey, error) {
		pub, err := decode(data)
		if err != nil {
			return nil, err
		}
		return countingPubKey{PubKey: pub, n: &n}, nil
	}
	defer func() { crypto.PubKeyUnmarshallers[crypto.KeyType_MLDSA65] = decode }()

	// Run each operation, which verifies the bundle and, for a message, its
	// signature.
	check := func(name string, want int, run func() (ID, error)) {
		t.Helper()
		n = 0
		got, err := run()
		if err != nil || got != id {
			t.Errorf("%s: id %s, err %v", name, got, err)
		}
		if n != want {
			t.Errorf("%s verified %d signatures, want %d", name, n, want)
		}
	}
	check("RegisterBundle", 1, func() (ID, error) { return NewMemoryKeyResolver().RegisterBundle(bundle) })
	check("NewPeerWithBundle", 1, func() (ID, error) {
		p, err := NewPeerWithBundle(bundle)
		if err != nil {
			return "", err
		}
		return p.GetPeerID(), nil
	})
	check("ExtractAndVerify", 2, func() (ID, error) {
		_, got, err := msg.ExtractAndVerify("test")
		return got, err
	})
}
