package p2ptls

import (
	"crypto/x509"
	"io"

	"github.com/s4wave/spacewave/net/peer"
)

// IdentityConfig is used to configure an Identity.
type IdentityConfig struct {
	// CertTemplate overrides the generated TLS certificate template.
	CertTemplate *x509.Certificate
	// KeyLogWriter receives NSS-format TLS secrets when set.
	KeyLogWriter io.Writer
	// KeyBundle carries the peer's post-quantum key bundle when set.
	KeyBundle *peer.PeerKeyBundle
	// KeyResolver resolves peer key bundles for verification when set.
	KeyResolver *peer.MemoryKeyResolver
}

// IdentityOption transforms an IdentityConfig to apply optional settings.
type IdentityOption func(r *IdentityConfig)

// WithCertTemplate specifies the template to use when generating a new certificate.
func WithCertTemplate(template *x509.Certificate) IdentityOption {
	return func(c *IdentityConfig) {
		c.CertTemplate = template
	}
}

// WithKeyLogWriter optionally specifies a destination for TLS master secrets
// in NSS key log format that can be used to allow external programs
// such as Wireshark to decrypt TLS connections.
func WithKeyLogWriter(w io.Writer) IdentityOption {
	return func(c *IdentityConfig) {
		c.KeyLogWriter = w
	}
}

// WithKeyBundle attaches a self-signed PeerKeyBundle (carrying the peer's
// signing and KEM public keys) to the TLS identity certificate extension.
func WithKeyBundle(bundle *peer.PeerKeyBundle) IdentityOption {
	return func(c *IdentityConfig) {
		c.KeyBundle = bundle
	}
}

// WithKeyResolver registers verified remote PeerKeyBundles received during
// p2ptls handshakes into resolver so callers immediately have remote KEM keys.
func WithKeyResolver(resolver *peer.MemoryKeyResolver) IdentityOption {
	return func(c *IdentityConfig) {
		c.KeyResolver = resolver
	}
}
