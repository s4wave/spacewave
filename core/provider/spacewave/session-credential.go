package provider_spacewave

import (
	"context"
	"crypto/subtle"
	"sync"

	"github.com/aperturerobotics/util/scrub"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// SessionCredential is one unlocked Session generation's revocable key handle.
// A transport or signed call must never use its key after lock or logout returns.
// Revocation cancels network work and fences synchronous key use before clearing
// the key. Holders retain this handle, never its underlying private key.
type SessionCredential struct {
	// mtx fences synchronous key operations against revocation.
	mtx sync.Mutex
	// priv holds the private key until revocation, guarded by mtx.
	priv crypto.PrivKey
	// public preserves the generation's identity after revocation.
	public crypto.PubKey
	// bundle preserves the immutable PQ PeerKeyBundle after revocation, or nil.
	bundle *peer.PeerKeyBundle
	// kemPub preserves the immutable PQ KEM public key after revocation, or nil.
	kemPub crypto.KemPubKey
	// ctx cancels work belonging to this unlocked generation.
	ctx context.Context
	// cancel revokes the generation's work without waiting for network cleanup.
	cancel context.CancelFunc
}

// newSessionCredential binds a private key to one unlocked lifetime.
func newSessionCredential(ctx context.Context, priv crypto.PrivKey) *SessionCredential {
	lifetime, cancel := context.WithCancel(ctx)
	cred := &SessionCredential{priv: priv, public: priv.GetPublic(), ctx: lifetime, cancel: cancel}
	if bpk, ok := priv.(peer.BundlePrivKey); ok {
		cred.bundle = bpk.GetKeyBundle()
		if kem := bpk.GetKemPrivKey(); kem != nil {
			cred.kemPub = kem.GetPublic()
		}
	}
	return cred
}

// Context returns the lifetime transport and repair work must use.
func (c *SessionCredential) Context() context.Context { return c.ctx }

// Revoked reports whether this generation has lost signing authority.
func (c *SessionCredential) Revoked() bool { return c.ctx.Err() != nil }

// Sign signs while excluding revocation, with no network work under the fence.
func (c *SessionCredential) Sign(payload []byte) ([]byte, error) {
	// Fence this synchronous signature against credential revocation.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.priv == nil || c.ctx.Err() != nil {
		return nil, ErrSigningUnavailable
	}
	return c.priv.Sign(payload)
}

// Decrypt decrypts with the live key while excluding revocation.
func (c *SessionCredential) Decrypt(context string, ciphertext []byte) ([]byte, error) {
	return c.decrypt(peer.DecryptWithPrivKey, context, ciphertext)
}

// DecryptStored decrypts stored data with the live key while excluding
// revocation, so grants and envelopes addressed to the Session open through
// the handle.
func (c *SessionCredential) DecryptStored(context string, ciphertext []byte) ([]byte, error) {
	return c.decrypt(peer.DecryptStoredWithPrivKey, context, ciphertext)
}

// decrypt runs a decrypt function with the live key while excluding revocation.
func (c *SessionCredential) decrypt(
	decrypt func(crypto.PrivKey, string, []byte) ([]byte, error),
	context string,
	ciphertext []byte,
) ([]byte, error) {
	// Fence this synchronous decryption against credential revocation.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.priv == nil || c.ctx.Err() != nil {
		return nil, ErrSigningUnavailable
	}
	return decrypt(c.priv, context, ciphertext)
}

// Raw serializes a live key for local credential storage.
func (c *SessionCredential) Raw() ([]byte, error) {
	// Exclude revocation while copying the local credential.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.priv == nil || c.ctx.Err() != nil {
		return nil, ErrSigningUnavailable
	}
	return c.priv.Raw()
}

// GetPublic returns the immutable public identity, including after revocation.
func (c *SessionCredential) GetPublic() crypto.PubKey { return c.public }

// Type returns the generation's key algorithm.
func (c *SessionCredential) Type() crypto.KeyType { return c.public.Type() }

// GetKeyBundle returns a clone of the immutable PQ PeerKeyBundle, or nil.
func (c *SessionCredential) GetKeyBundle() *peer.PeerKeyBundle {
	if c.bundle == nil {
		return nil
	}
	return c.bundle.CloneVT()
}

// GetKemPrivKey returns a revocation-fenced KEM private key handle, or nil.
func (c *SessionCredential) GetKemPrivKey() crypto.KemPrivKey {
	if c.kemPub == nil {
		return nil
	}
	return &fencedKemPrivKey{cred: c}
}

// Equals compares serialized keys without nesting two credential fences.
func (c *SessionCredential) Equals(other crypto.Key) bool {
	// Reject nil, mismatched key types, and non-private keys without touching
	// borrowed public-key buffers.
	if other == nil || c.Type() != other.Type() {
		return false
	}
	otherPriv, ok := other.(crypto.PrivKey)
	if !ok {
		return false
	}

	// Require matching PQ bundle identities when either key carries a bundle.
	var otherBundle *peer.PeerKeyBundle
	if bpk, ok := otherPriv.(peer.BundlePrivKey); ok {
		otherBundle = bpk.GetKeyBundle()
	}
	if (c.bundle != nil || otherBundle != nil) && !c.bundle.EqualVT(otherBundle) {
		return false
	}

	// Snapshot each key separately so comparison cannot deadlock with revocation.
	// Do not scrub b because crypto.Key.Raw does not promise an owned copy.
	a, err := c.Raw()
	if err != nil {
		return false
	}
	defer scrub.Scrub(a)
	b, err := otherPriv.Raw()
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(a, b) == 1
}

// fencedKemPrivKey gates KEM decapsulation and raw serialization through its
// owning SessionCredential's revocation fence.
type fencedKemPrivKey struct {
	// cred owns the fenced private key material.
	cred *SessionCredential
}

// Type returns the KEM algorithm type.
func (k *fencedKemPrivKey) Type() crypto.KemType { return k.cred.kemPub.Type() }

// GetPublic returns the immutable KEM encapsulation public key.
func (k *fencedKemPrivKey) GetPublic() crypto.KemPubKey { return k.cred.kemPub }

// Raw returns the raw KEM private key bytes while the credential is live.
func (k *fencedKemPrivKey) Raw() ([]byte, error) {
	// Fence raw key reads against credential revocation.
	k.cred.mtx.Lock()
	defer k.cred.mtx.Unlock()
	if k.cred.priv == nil || k.cred.ctx.Err() != nil {
		return nil, ErrSigningUnavailable
	}
	bpk, ok := k.cred.priv.(peer.BundlePrivKey)
	if !ok || bpk.GetKemPrivKey() == nil {
		return nil, ErrSigningUnavailable
	}
	return bpk.GetKemPrivKey().Raw()
}

// Decapsulate recovers the shared secret while the credential is live.
func (k *fencedKemPrivKey) Decapsulate(ciphertext []byte) ([]byte, error) {
	// Fence decapsulation against credential revocation.
	k.cred.mtx.Lock()
	defer k.cred.mtx.Unlock()
	if k.cred.priv == nil || k.cred.ctx.Err() != nil {
		return nil, ErrSigningUnavailable
	}
	bpk, ok := k.cred.priv.(peer.BundlePrivKey)
	if !ok || bpk.GetKemPrivKey() == nil {
		return nil, ErrSigningUnavailable
	}
	return bpk.GetKemPrivKey().Decapsulate(ciphertext)
}

// Equals reports whether k and other hold identical live KEM keys.
func (k *fencedKemPrivKey) Equals(other crypto.KemPrivKey) bool {
	// Snapshot raw bytes separately so comparison cannot deadlock with revocation.
	// Do not scrub b because crypto.KemPrivKey.Raw does not promise an owned copy.
	if other == nil || k.Type() != other.Type() {
		return false
	}
	a, err := k.Raw()
	if err != nil {
		return false
	}
	defer scrub.Scrub(a)
	b, err := other.Raw()
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(a, b) == 1
}

// revoke cancels this generation and waits only for local key operations.
func (c *SessionCredential) revoke() {
	// Cancel before taking the fence so network work can unwind concurrently.
	c.cancel()

	// Fence synchronous key use before lock can return.
	c.mtx.Lock()
	c.priv = nil
	c.mtx.Unlock()
}

// _ is a type assertion
var (
	_ crypto.PrivKey = (*SessionCredential)(nil)
	_ peer.Decrypter = (*SessionCredential)(nil)
)
