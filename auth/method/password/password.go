package auth_method_password

import (
	"context"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	auth_method "github.com/s4wave/spacewave/auth/method"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// MethodID is the auth method ID.
const MethodID = "password"

// ControllerID is the auth method controller ID.
const ControllerID = "auth/method/" + MethodID

// Version is the version of the password method implementation.
var Version = controller.MustParseVersion("0.1.0")

// PasswordMethod implements password-based auth via scrypt+blake3 KDF.
type PasswordMethod struct{}

// NewPasswordMethod constructs the PasswordMethod.
func NewPasswordMethod() *PasswordMethod {
	return &PasswordMethod{}
}

// NewMethod constructs the password method as an auth method.
func NewMethod(
	ctx context.Context,
	le *logrus.Entry,
	handler auth_method.Handler,
) (auth_method.Method, error) {
	return NewPasswordMethod(), nil
}

// _ is a type assertion.
var _ auth_method.Constructor = NewMethod

// GetMethodID returns the auth method ID.
func (p *PasswordMethod) GetMethodID() string {
	return MethodID
}

// UnmarshalParameters unmarshals+validates parameters from binary.
func (p *PasswordMethod) UnmarshalParameters(data []byte) (auth_method.Parameters, error) {
	params := &Parameters{}
	if err := params.UnmarshalVT(data); err != nil {
		return nil, err
	}
	if err := params.Validate(); err != nil {
		return nil, err
	}
	return params, nil
}

// Authenticate authenticates with existing auth parameters.
// authSecretData is the password bytes.
func (p *PasswordMethod) Authenticate(paramsi auth_method.Parameters, authSecretData []byte) (crypto.PrivKey, error) {
	// Require the password parameter type used by this method.
	params, ok := paramsi.(*Parameters)
	if !ok {
		return nil, errors.New("params object not recognized")
	}

	// Require secret data before deriving the private key.
	if len(authSecretData) == 0 {
		return nil, errors.New("auth secret data must be set")
	}

	// Derive the key to completion: the auth method API carries no context.
	return deriveKey(context.Background(), params, authSecretData)
}

// Execute executes the auth method.
func (p *PasswordMethod) Execute(ctx context.Context) error {
	return nil
}

// Close closes all resources related to the auth method.
func (p *PasswordMethod) Close() {}

// _ is a type assertion.
var _ auth_method.Method = (*PasswordMethod)(nil)
