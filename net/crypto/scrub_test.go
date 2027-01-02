package crypto

import (
	"bytes"
	"crypto/rand"
	"testing"
)

// rawPrivKey is a PrivKey that remembers the buffer Raw returned.
type rawPrivKey struct {
	PrivKey

	// raw is the last buffer Raw returned.
	raw []byte
}

// Raw returns and remembers a copy of the key.
func (k *rawPrivKey) Raw() (raw []byte, err error) {
	k.raw, err = k.PrivKey.Raw()
	return k.raw, err
}

// rawKemPrivKey is a KemPrivKey that remembers the buffer Raw returned.
type rawKemPrivKey struct {
	KemPrivKey

	// raw is the last buffer Raw returned.
	raw []byte
}

// Raw returns and remembers a copy of the key.
func (k *rawKemPrivKey) Raw() (raw []byte, err error) {
	k.raw, err = k.KemPrivKey.Raw()
	return k.raw, err
}

// TestMarshalScrubsRawKeys checks that marshaling a private key leaves no other
// copy of it in memory and returns a key that still decodes.
func TestMarshalScrubsRawKeys(t *testing.T) {
	// Marshal a signing key.
	priv, _, err := GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key := &rawPrivKey{PrivKey: priv}
	data, err := MarshalPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key.raw, make([]byte, len(key.raw))) {
		t.Error("the raw signing key was not scrubbed")
	}
	if got, err := UnmarshalPrivateKey(data); err != nil || !got.Equals(priv) {
		t.Errorf("the marshaled signing key does not decode: %v", err)
	}

	// Marshal a KEM key.
	kemPriv, _, err := GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kemKey := &rawKemPrivKey{KemPrivKey: kemPriv}
	data, err = MarshalDecapsulationKey(kemKey)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(kemKey.raw, make([]byte, len(kemKey.raw))) {
		t.Error("the raw KEM key was not scrubbed")
	}
	if got, err := UnmarshalDecapsulationKey(data); err != nil || !got.Equals(kemPriv) {
		t.Errorf("the marshaled KEM key does not decode: %v", err)
	}
}
