// Package p2ptls provides TLS identity for bifrost peer authentication.
//
// It generates x509 certificates with an embedded signed public key extension
// (OID 1.3.6.1.4.1.53594.1.1) that cryptographically ties the TLS certificate
// to a bifrost peer identity. Wire-compatible with go-libp2p's TLS handshake.
//
// Loosely based on the go-libp2p TLS implementation, covered under the MIT
// license: https://github.com/libp2p/go-libp2p/tree/master/p2p/security/tls
// Original reference commit: github.com/aperturerobotics/go-libp2p@5cfbb50b74e0
package p2ptls

import (
	gocrypto "crypto"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"io"
	"math/big"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	certValidityPeriod = 100 * 365 * 24 * time.Hour // ~100 years
	certificatePrefix  = "libp2p-tls-handshake:"
)

var (
	extensionID       = getPrefixedExtensionID([]int{1, 1})
	extensionCritical bool // so tests can mark the extension critical
)

type signedKey struct {
	PubKey    []byte
	Signature []byte
	Bundle    []byte `asn1:"optional"`
}

// Identity is used to secure connections with TLS.
type Identity struct {
	config      tls.Config
	keyResolver *peer.MemoryKeyResolver
}

// IdentityConfig is used to configure an Identity.
type IdentityConfig struct {
	CertTemplate *x509.Certificate
	KeyLogWriter io.Writer
	KeyBundle    *peer.PeerKeyBundle
	KeyResolver  *peer.MemoryKeyResolver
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

// peerCurves are the key exchanges peers offer and accept: the post-quantum
// hybrid, and X25519 for a peer without it. Go's default set must not apply. It
// changes between Go releases, and it includes the NIST curves, which GoScript
// does not implement. From Go 1.27.5 a client with the default set generates a
// P-384 key for every handshake, so a browser peer could not connect at all.
var peerCurves = []tls.CurveID{tls.X25519MLKEM768, tls.X25519}

// NewIdentity creates a new TLS identity from a bifrost private key.
func NewIdentity(privKey crypto.PrivKey, opts ...IdentityOption) (*Identity, error) {
	// Apply identity options before generating the certificate template.
	config := IdentityConfig{}
	for _, opt := range opts {
		opt(&config)
	}
	if config.KeyBundle == nil {
		if b, ok := privKey.(peer.BundlePrivKey); ok {
			config.KeyBundle = b.GetKeyBundle()
		}
	}

	// Build a default certificate template when none was supplied.
	var err error
	if config.CertTemplate == nil {
		config.CertTemplate, err = certTemplate()
		if err != nil {
			return nil, err
		}
	}

	// Bind the private key (and optional PeerKeyBundle) to the TLS certificate.
	cert, err := keyToCertificateWithBundle(privKey, config.CertTemplate, config.KeyBundle)
	if err != nil {
		return nil, err
	}
	return &Identity{
		keyResolver: config.KeyResolver,
		config: tls.Config{
			MinVersion:         tls.VersionTLS13,
			CurvePreferences:   peerCurves,
			InsecureSkipVerify: true, //nolint:gosec // Not insecure: we verify the cert chain ourselves.
			ClientAuth:         tls.RequireAnyClientCert,
			Certificates:       []tls.Certificate{*cert},
			VerifyConnection: func(_ tls.ConnectionState) error {
				panic("tls config not specialized for peer")
			},
			SessionTicketsDisabled: true,
			KeyLogWriter:           config.KeyLogWriter,
		},
	}, nil
}

// ConfigForPeer creates a new single-use tls.Config that verifies the peer's
// certificate chain and returns the peer's public key via the channel. If the
// peer ID is empty, the returned config will accept any peer.
func (i *Identity) ConfigForPeer(remote peer.ID) (*tls.Config, <-chan crypto.PubKey) {
	// Clone the base config and install peer certificate verification.
	keyCh := make(chan crypto.PubKey, 1)
	conf := i.config.Clone()
	conf.VerifyConnection = func(cs tls.ConnectionState) (err error) {
		// Translate certificate processing panics and close the peer key result.
		defer func() {
			if rerr := recover(); rerr != nil {
				err = errors.Errorf("panic processing peer certificate: %s", rerr)
			}
		}()
		defer close(keyCh)

		// Require a remote certificate before extracting the peer identity.
		if len(cs.PeerCertificates) == 0 {
			return errors.New("expected peer certificate")
		}

		// Extract and validate the signed peer public key and optional PeerKeyBundle.
		pubKey, bundle, err := PubKeyAndBundleFromCertChain(cs.PeerCertificates)
		if err != nil {
			return err
		}

		// Enforce the requested remote peer identity strictly matching the
		// certificate's effective identity (bundle ID when a bundle is present,
		// otherwise signing public key ID).
		if remote != "" {
			var matched bool
			if bundle != nil {
				matched = remote.MatchesBundle(bundle)
			} else {
				matched = remote.MatchesPublicKey(pubKey)
			}
			if !matched {
				var (
					actualID peer.ID
					idErr    error
				)
				if bundle != nil {
					actualID, idErr = peer.IDFromBundle(bundle)
				} else {
					actualID, idErr = peer.IDFromPublicKey(pubKey)
				}
				if idErr != nil {
					return errors.Errorf("peer ID mismatch: expected %s, could not determine actual: %s", remote, idErr)
				}
				return errors.Errorf("peer ID mismatch: expected %s, got %s", remote, actualID)
			}
		}

		// Register any verified remote PeerKeyBundle into the session KeyResolver.
		if bundle != nil && i.keyResolver != nil {
			if _, regErr := i.keyResolver.RegisterBundle(bundle); regErr != nil {
				return errors.Wrap(regErr, "register remote peer key bundle")
			}
		}

		// Publish the verified public key to the transport caller.
		keyCh <- pubKey
		return nil
	}
	return conf, keyCh
}

// PubKeyFromCertChain verifies the certificate chain and extracts the remote's public key.
func PubKeyFromCertChain(chain []*x509.Certificate) (crypto.PubKey, error) {
	pubKey, _, err := PubKeyAndBundleFromCertChain(chain)
	return pubKey, err
}

// PubKeyAndBundleFromCertChain verifies the certificate chain and extracts the
// remote peer's signing public key and optional self-signed PeerKeyBundle.
func PubKeyAndBundleFromCertChain(chain []*x509.Certificate) (crypto.PubKey, *peer.PeerKeyBundle, error) {
	// Require the single self-signed certificate used by the peer protocol.
	if len(chain) != 1 {
		return nil, nil, errors.New("expected one certificate in the chain")
	}

	// Build a trust pool and locate the embedded signed-key extension.
	cert := chain[0]
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	var found bool
	var keyExt pkix.Extension
	for _, ext := range cert.Extensions {
		if slices.Equal(ext.Id, extensionID) {
			keyExt = ext
			found = true
			for idx, oident := range cert.UnhandledCriticalExtensions {
				if oident.Equal(ext.Id) {
					cert.UnhandledCriticalExtensions = slices.Delete(cert.UnhandledCriticalExtensions, idx, idx+1)
					break
				}
			}
			break
		}
	}
	if !found {
		return nil, nil, errors.New("expected certificate to contain the key extension")
	}

	// Verify the certificate chain before decoding the signed key.
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool}); err != nil {
		return nil, nil, errors.Wrap(err, "certificate verification failed")
	}

	// Decode the signed public key and verify its certificate binding.
	var sk signedKey
	if _, err := asn1.Unmarshal(keyExt.Value, &sk); err != nil {
		return nil, nil, errors.Wrap(err, "unmarshalling signed certificate failed")
	}

	// ML-DSA-65 identities sign the TLS 1.3 certificate directly to keep the
	// handshake flight within QUIC's 16 KiB crypto stream limit; legacy keys
	// delegate to an ephemeral certificate key via sk.PubKey + sk.Signature.
	var (
		pubKey crypto.PubKey
		err    error
	)
	if len(sk.PubKey) == 0 && len(sk.Signature) == 0 {
		mldsaPub, ok := cert.PublicKey.(*mldsa.PublicKey)
		if !ok {
			return nil, nil, errors.New("expected signed key extension for non-ML-DSA-65 certificate")
		}
		pubKey, err = crypto.UnmarshalMLDSA65PublicKey(mldsaPub.Bytes())
		if err != nil {
			return nil, nil, errors.Wrap(err, "unmarshalling certificate mldsa65 public key failed")
		}
	} else {
		pubKey, err = crypto.UnmarshalPublicKey(sk.PubKey)
		if err != nil {
			return nil, nil, errors.Wrap(err, "unmarshalling public key failed")
		}

		// Verify the peer signature that binds the identity to the certificate key.
		certKeyPub, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
		if err != nil {
			return nil, nil, err
		}
		valid, err := pubKey.Verify(append([]byte(certificatePrefix), certKeyPub...), sk.Signature)
		if err != nil {
			return nil, nil, errors.Wrap(err, "signature verification failed")
		}
		if !valid {
			return nil, nil, errors.New("signature invalid")
		}
	}

	// Decode and verify the optional PeerKeyBundle, requiring its signing key to match pubKey.
	var bundle *peer.PeerKeyBundle
	if len(sk.Bundle) > 0 {
		bundle = &peer.PeerKeyBundle{}
		if err := bundle.UnmarshalVT(sk.Bundle); err != nil {
			return nil, nil, errors.Wrap(err, "unmarshal peer key bundle")
		}
		if bundle.GetSigningKey().SizeVT() == 0 {
			rawPub, err := pubKey.Raw()
			if err != nil {
				return nil, nil, errors.Wrap(err, "marshal signing public key for bundle")
			}
			bundle.SigningKey = &crypto.PublicKey{
				KeyType: pubKey.Type(),
				Data:    rawPub,
			}
		}
		bundleSigPub, _, err := bundle.Verify()
		if err != nil {
			return nil, nil, errors.Wrap(err, "verify peer key bundle")
		}
		if !bundleSigPub.Equals(pubKey) {
			return nil, nil, errors.New("peer key bundle signing key does not match certificate identity")
		}
	}
	return pubKey, bundle, nil
}

// GenerateSignedExtension uses the provided private key to sign the public key,
// and returns the signature within a pkix.Extension. This extension is included
// in a certificate to cryptographically tie it to the bifrost private key.
func GenerateSignedExtension(sk crypto.PrivKey, pubKey gocrypto.PublicKey) (pkix.Extension, error) {
	return generateSignedExtensionWithBundle(sk, pubKey, nil)
}

func generateSignedExtensionWithBundle(sk crypto.PrivKey, pubKey gocrypto.PublicKey, bundle *peer.PeerKeyBundle) (pkix.Extension, error) {
	// Marshal the identity key and certificate key before signing them.
	keyBytes, err := crypto.MarshalPublicKey(sk.GetPublic())
	if err != nil {
		return pkix.Extension{}, err
	}
	certKeyPub, err := x509.MarshalPKIXPublicKey(pubKey)
	if err != nil {
		return pkix.Extension{}, err
	}
	signature, err := sk.Sign(append([]byte(certificatePrefix), certKeyPub...))
	if err != nil {
		return pkix.Extension{}, err
	}

	// Optionally marshal the peer's self-signed PeerKeyBundle into the extension.
	var bundleBytes []byte
	if bundle != nil {
		bundleBytes, err = bundle.MarshalVT()
		if err != nil {
			return pkix.Extension{}, errors.Wrap(err, "marshal peer key bundle")
		}
	}

	// Encode the signed key extension for certificate installation.
	value, err := asn1.Marshal(signedKey{
		PubKey:    keyBytes,
		Signature: signature,
		Bundle:    bundleBytes,
	})
	if err != nil {
		return pkix.Extension{}, err
	}
	return pkix.Extension{Id: extensionID, Critical: extensionCritical, Value: value}, nil
}

// keyToCertificateWithBundle builds an x509 certificate tied to sk and an
// optional PeerKeyBundle. ML-DSA-65 identities sign the TLS 1.3 certificate
// directly with sk and omit the duplicated signing public key and delegation
// signature so the Certificate + CertificateVerify flight fits inside QUIC's
// 16 KiB crypto stream limit. Legacy identities use an ephemeral Ed25519 leaf
// key signed in the extension.
func keyToCertificateWithBundle(sk crypto.PrivKey, certTmpl *x509.Certificate, bundle *peer.PeerKeyBundle) (*tls.Certificate, error) {
	// Direct ML-DSA-65 certificate path: use the identity key itself so the
	// certificate + PeerKeyBundle + CertificateVerify fit under 16 KiB.
	var (
		certKey    gocrypto.Signer
		certPubKey gocrypto.PublicKey
		extension  pkix.Extension
		err        error
	)
	if sk.Type() == crypto.KeyType_MLDSA65 {
		stdKey, stdErr := crypto.PrivKeyToStdKey(sk)
		if stdErr != nil {
			return nil, stdErr
		}
		mldsaKey, ok := stdKey.(*mldsa.PrivateKey)
		if !ok {
			return nil, errors.Errorf("expected *mldsa.PrivateKey, got %T", stdKey)
		}
		certKey = mldsaKey
		certPubKey = mldsaKey.PublicKey()

		// Strip the duplicated signing public key from the wire bundle; the
		// receiver reconstructs it from cert.PublicKey before verifying.
		var bundleBytes []byte
		if bundle != nil {
			compact := bundle.CloneVT()
			compact.SigningKey = nil
			bundleBytes, err = compact.MarshalVT()
			if err != nil {
				return nil, errors.Wrap(err, "marshal compact peer key bundle")
			}
		}
		value, marshalErr := asn1.Marshal(signedKey{Bundle: bundleBytes})
		if marshalErr != nil {
			return nil, marshalErr
		}
		extension = pkix.Extension{Id: extensionID, Critical: extensionCritical, Value: value}
	} else {
		_, edKey, genErr := ed25519.GenerateKey(rand.Reader)
		if genErr != nil {
			return nil, genErr
		}
		certKey = edKey
		certPubKey = edKey.Public()
		extension, err = generateSignedExtensionWithBundle(sk, certPubKey, bundle)
		if err != nil {
			return nil, err
		}
	}
	certTmpl.ExtraExtensions = append(certTmpl.ExtraExtensions, extension)

	// Issue the self-signed certificate with the peer identity extension.
	certDER, err := x509.CreateCertificate(rand.Reader, certTmpl, certTmpl, certPubKey, certKey)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{
		Certificate: [][]byte{certDER},
		PrivateKey:  certKey,
	}, nil
}

// certTemplate returns the template for generating an Identity's TLS certificates.
func certTemplate() (*x509.Certificate, error) {
	// Generate the certificate serial number within the supported range.
	bigNum := big.NewInt(1 << 62)
	sn, err := rand.Int(rand.Reader, bigNum)
	if err != nil {
		return nil, err
	}

	// Generate the independent serial number for the certificate subject.
	subjectSN, err := rand.Int(rand.Reader, bigNum)
	if err != nil {
		return nil, err
	}

	return &x509.Certificate{
		SerialNumber: sn,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(certValidityPeriod),
		Subject:      pkix.Name{SerialNumber: subjectSN.String()},
	}, nil
}
