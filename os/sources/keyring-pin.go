package os_sources

// KeyringPin pins the cryptographic public keys trusted to verify one source
// snapshot or package set.
type KeyringPin struct {
	// Format identifies the signature scheme: "ed25519" or "openpgp".
	Format string
	// KeyID is the fingerprint or hex key identifier logged in trust evidence.
	KeyID string
	// PublicKey holds the raw Ed25519 public key bytes or armored/binary OpenPGP
	// keyring bytes.
	PublicKey []byte
}
