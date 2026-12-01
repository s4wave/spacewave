package peer

import (
	"crypto/ed25519"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
)

// EncryptToPubKey encrypts a message to a public key.
//
// Supported types: Ed25519
// Context must be same when decrypting.
//
// Context should be globally unique, and application-specific.
// A good format for ctx strings is: [application] [commit timestamp] [purpose]
// e.g., "example.com 2019-12-25 16:18:03 session tokens v1"
// The purpose of these requirements is to ensure that an attacker cannot trick two different applications into using the same context string.
func EncryptToPubKey(pubKey crypto.PubKey, context string, msgSrc []byte) ([]byte, error) {
	// Convert the public key to its standard representation.
	spKey, err := crypto.PubKeyToStdKey(pubKey)
	if err != nil {
		return nil, err
	}

	// Dispatch encryption to the implementation for the key type.
	switch t := spKey.(type) {
	case ed25519.PublicKey:
		return EncryptToEd25519(t, context, msgSrc)
	default:
		return nil, errors.Errorf("unhandled public key type: %s", pubKey.Type().String())
	}
}

// Decrypter is a private key handle that decrypts with a key it does not hand
// out, such as a key it can revoke. DecryptWithPrivKey delegates to it.
type Decrypter interface {
	// Decrypt decrypts ciphertext as DecryptWithPrivKey does with the
	// handle's key.
	Decrypt(context string, ciphertext []byte) ([]byte, error)
	// DecryptStored decrypts ciphertext as DecryptStoredWithPrivKey does with
	// the handle's key.
	DecryptStored(context string, ciphertext []byte) ([]byte, error)
}

// DecryptWithPrivKey decrypts with the given private key.
//
// Supported types: Ed25519, and any key handle implementing Decrypter.
// Context must be same as when encrypting.
func DecryptWithPrivKey(privKey crypto.PrivKey, context string, ciphertext []byte) ([]byte, error) {
	// Let a key handle decrypt with the key it holds.
	if d, ok := privKey.(Decrypter); ok {
		return d.Decrypt(context, ciphertext)
	}

	// Convert the private key to its standard representation.
	spKey, err := crypto.PrivKeyToStdKey(privKey)
	if err != nil {
		return nil, err
	}

	// Dispatch decryption to the implementation for the key type.
	switch t := spKey.(type) {
	case *ed25519.PrivateKey:
		return DecryptWithEd25519(*t, context, ciphertext)
	default:
		return nil, errors.Errorf("unhandled private key type: %s", privKey.Type().String())
	}
}

// DecryptStoredWithPrivKey decrypts stored ciphertext with the given private
// key, also accepting ciphertext from GoScript v0.5.5 browser builds (see
// DecryptStoredWithEd25519). Use it only to read stored data, never live
// traffic.
//
// Supported types: Ed25519, and any key handle implementing Decrypter.
func DecryptStoredWithPrivKey(privKey crypto.PrivKey, context string, ciphertext []byte) ([]byte, error) {
	// Let a key handle decrypt with the key it holds.
	if d, ok := privKey.(Decrypter); ok {
		return d.DecryptStored(context, ciphertext)
	}

	// Convert the private key to its standard representation.
	spKey, err := crypto.PrivKeyToStdKey(privKey)
	if err != nil {
		return nil, err
	}

	// Dispatch decryption to the implementation for the key type.
	switch t := spKey.(type) {
	case *ed25519.PrivateKey:
		return DecryptStoredWithEd25519(*t, context, ciphertext)
	default:
		return nil, errors.Errorf("unhandled private key type: %s", privKey.Type().String())
	}
}
