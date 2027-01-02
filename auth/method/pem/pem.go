// Package auth_method_pem implements a PEM backup key auth method.
package auth_method_pem

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	auth_method "github.com/s4wave/spacewave/auth/method"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/sirupsen/logrus"
)

// MethodID is the auth method ID for PEM backup keys.
const MethodID = "pem"

// PemMethod implements the auth method interface for PEM backup keys.
type PemMethod struct{}

// NewPemMethod constructs a PemMethod.
func NewPemMethod() *PemMethod {
	return &PemMethod{}
}

// NewMethod constructs the PEM method as an auth method.
func NewMethod(
	ctx context.Context,
	le *logrus.Entry,
	handler auth_method.Handler,
) (auth_method.Method, error) {
	return NewPemMethod(), nil
}

// _ is a type assertion
var _ auth_method.Constructor = NewMethod

// GetMethodID returns the auth method ID.
func (p *PemMethod) GetMethodID() string {
	return MethodID
}

// Execute executes the auth method.
func (p *PemMethod) Execute(ctx context.Context) error {
	return nil
}

// Close closes all resources related to the auth method.
func (p *PemMethod) Close() {}

// UnmarshalParameters unmarshals+validates parameters from binary.
// The data is the PEM-encoded public key bytes.
func (p *PemMethod) UnmarshalParameters(data []byte) (auth_method.Parameters, error) {
	params := &PemParameters{PubKeyPem: data}
	if err := params.Validate(); err != nil {
		return nil, err
	}
	return params, nil
}

// Authenticate authenticates with existing auth parameters.
// authSecretData is the full PEM private key file bytes.
func (p *PemMethod) Authenticate(paramsi auth_method.Parameters, authSecretData []byte) (crypto.PrivKey, error) {
	// Require valid PEM public-key parameters before parsing the private key.
	params, ok := paramsi.(*PemParameters)
	if !ok {
		return nil, errors.New("params object not recognized")
	}
	paramPriv, expectedPub, err := keypem.ParseKeyPem(params.PubKeyPem)
	if err != nil {
		return nil, errors.Wrap(err, "parse expected pub key pem")
	}
	if paramPriv != nil {
		scrubPrivKey(paramPriv)
		return nil, errors.New("pub key pem must not contain a private key")
	}
	if expectedPub == nil {
		return nil, errors.New("no public key found in pem parameters")
	}

	// Require private-key data for authentication.
	if len(authSecretData) == 0 {
		return nil, errors.New("auth secret data must be set")
	}

	// Parse and validate the supplied private key against the expected public key.
	privKey, err := keypem.ParsePrivKeyPem(authSecretData)
	if err != nil {
		return nil, errors.Wrap(err, "parse pem private key")
	}
	if privKey == nil {
		return nil, errors.New("no private key found in pem data")
	}
	if !privKey.GetPublic().Equals(expectedPub) {
		scrubPrivKey(privKey)
		return nil, errors.New("pem private key does not match expected public key")
	}
	return privKey, nil
}

// GenerateBackupKey creates a new Ed25519 keypair for PEM backup.
// Returns the private key PEM and public key PEM bytes.
func GenerateBackupKey() (privPem []byte, pubPem []byte, err error) {
	// Generate the Ed25519 private key used for the backup and scrub it on exit.
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, nil, errors.Wrap(err, "generate ed25519 key")
	}
	defer scrubPrivKey(priv)

	// Encode the private key as PEM.
	privPem, err = keypem.MarshalPrivKeyPem(priv)
	if err != nil {
		return nil, nil, errors.Wrap(err, "marshal private key pem")
	}

	// Encode the corresponding public key as PEM, scrubbing privPem on error.
	pubPem, err = keypem.MarshalPubKeyPem(priv.GetPublic())
	if err != nil {
		scrub.Scrub(privPem)
		return nil, nil, errors.Wrap(err, "marshal public key pem")
	}
	return privPem, pubPem, nil
}

// scrubPrivKey zeroes the underlying bytes of an Ed25519 private key.
func scrubPrivKey(priv crypto.PrivKey) {
	type ed25519StdKey interface {
		GetStdKey() ed25519.PrivateKey
	}
	if k, ok := priv.(ed25519StdKey); ok {
		scrub.Scrub(k.GetStdKey())
	}
}

// _ is a type assertion
var _ auth_method.Method = (*PemMethod)(nil)
