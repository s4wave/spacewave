package auth_method_pem

import (
	"github.com/pkg/errors"
	auth_method "github.com/s4wave/spacewave/auth/method"
	"github.com/s4wave/spacewave/net/keypem"
)

// PemParameters stores the PEM-encoded public key for verification.
type PemParameters struct {
	// PubKeyPem is the PEM-encoded public key bytes.
	PubKeyPem []byte
}

// MarshalVT marshals the parameters to binary.
func (p *PemParameters) MarshalVT() ([]byte, error) {
	return p.PubKeyPem, nil
}

// Validate validates the parameters by parsing the PEM public key.
func (p *PemParameters) Validate() error {
	// Require PEM public-key data before parsing.
	if len(p.PubKeyPem) == 0 {
		return errors.New("pub key pem must be set")
	}

	// Parse and validate the public key.
	pub, err := keypem.ParsePubKeyPem(p.PubKeyPem)
	if err != nil {
		return errors.Wrap(err, "parse pub key pem")
	}
	if pub == nil {
		return errors.New("no public key found in pem data")
	}
	return nil
}

// _ is a type assertion.
var _ auth_method.Parameters = (*PemParameters)(nil)
