// Package auth_method_password implements password-based entity key derivation
// using scrypt with a blake3-derived deterministic salt from the username.
package auth_method_password

import (
	"bytes"
	"context"
	"iter"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	auth_method "github.com/s4wave/spacewave/auth/method"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/util/blake3legacy"
	"github.com/zeebo/blake3"
)

// saltContext is the blake3 context for deterministic salt derivation.
var saltContext = "aperture/auth 2026-03-16 password-kdf salt v2"

// DefaultScryptN is the default scrypt N parameter (2^20).
const DefaultScryptN = 20

// DefaultScryptR is the default scrypt r parameter.
const DefaultScryptR = 8

// DefaultScryptP is the default scrypt p parameter.
const DefaultScryptP = 1

// MaxScryptN is the maximum accepted scrypt N parameter (log2 cost).
//
// Bounds the memory and time of deriving keys from untrusted parameters.
const MaxScryptN = DefaultScryptN

// MaxScryptR is the maximum accepted scrypt r parameter.
const MaxScryptR = DefaultScryptR

// MaxScryptP is the maximum accepted scrypt p parameter.
const MaxScryptP = 4

// saltLen is the required salt length.
const saltLen = 16

// passphraseContext is the blake3 context for the password key fed to scrypt.
const passphraseContext = "aperture/auth 2026-03-16 password-kdf passphrase v2" //nolint:gosec // a public KDF context, not a credential

// BuildParametersWithUsernamePassword builds Parameters and derives an
// Ed25519 private key from a username and password.
//
// The salt is derived deterministically: blake3.DeriveKey(context, username).
// No server-stored salt is needed.
func BuildParametersWithUsernamePassword(username string, password []byte) (*Parameters, crypto.PrivKey, error) {
	return BuildParametersWithUsernamePasswordContext(context.Background(), username, password)
}

// BuildParametersWithUsernamePasswordContext is
// BuildParametersWithUsernamePassword under a context. The key derivation,
// which takes seconds and 1GiB at the default cost, stops waiting when ctx is
// canceled and returns ctx's error. In a browser it also stops computing.
func BuildParametersWithUsernamePasswordContext(ctx context.Context, username string, password []byte) (*Parameters, crypto.PrivKey, error) {
	return buildParametersWithUsernamePassword(
		ctx,
		username,
		password,
		scryptCostN(),
		DefaultScryptR,
		DefaultScryptP,
	)
}

// buildParametersWithUsernamePassword builds Parameters with explicit scrypt
// settings and derives an Ed25519 private key from a username and password.
func buildParametersWithUsernamePassword(ctx context.Context, username string, password []byte, n, r, p uint32) (*Parameters, crypto.PrivKey, error) {
	// Derive the deterministic salt from the username.
	var salt [saltLen]byte
	blake3.DeriveKey(saltContext, []byte(username), salt[:])

	// Assemble the persisted password KDF parameters.
	params := &Parameters{
		Salt:    salt[:],
		ScryptN: n,
		ScryptR: r,
		ScryptP: p,
	}

	// Derive the private key from the assembled parameters.
	privKey, err := deriveKey(ctx, params, password)
	if err != nil {
		return nil, nil, err
	}
	return params, privKey, nil
}

// HasLegacyKey reports whether Spacewave browser builds compiled by GoScript
// v0.5.5 derived a different key from username and password than
// BuildParametersWithUsernamePassword does. Those builds hashed a username or
// password of 65 to 1024 bytes wrong (package blake3legacy).
func HasLegacyKey(username string, password []byte) bool {
	return blake3legacy.Diverges(len(username)) || blake3legacy.Diverges(len(password))
}

// KeysWithUsernamePassword yields the private keys a username and password
// may have derived, deriving each only when the caller asks for it. The first
// is the current key, the one BuildParametersWithUsernamePassword derives.
// When HasLegacyKey reports true, the second is the key the GoScript v0.5.5
// browser builds derived.
//
// The legacy key exists only to reach accounts those builds created. A caller
// may use it only after the account accepts it, by a public key the account
// stores or by the cloud accepting it, and never to create an account or
// add a keypair.
func KeysWithUsernamePassword(username string, password []byte) iter.Seq2[crypto.PrivKey, error] {
	return keysWithUsernamePassword(username, password, scryptCostN(), DefaultScryptR, DefaultScryptP)
}

// keysWithUsernamePassword is KeysWithUsernamePassword with explicit scrypt
// settings.
func keysWithUsernamePassword(username string, password []byte, n, r, p uint32) iter.Seq2[crypto.PrivKey, error] {
	return func(yield func(crypto.PrivKey, error) bool) {
		// Yield the current key, then the legacy key if there is one.
		ctx := context.Background()
		_, privKey, err := buildParametersWithUsernamePassword(ctx, username, password, n, r, p)
		if !yield(privKey, err) || err != nil {
			return
		}
		privKey, ok, err := legacyKeyWithUsernamePassword(ctx, username, password, n, r, p)
		if ok || err != nil {
			yield(privKey, err)
		}
	}
}

// LegacyKeyWithUsernamePassword derives the key Spacewave browser builds
// compiled by GoScript v0.5.5 derived from username and password. It reports
// false when HasLegacyKey does. The rules of KeysWithUsernamePassword for the
// legacy key apply.
func LegacyKeyWithUsernamePassword(username string, password []byte) (crypto.PrivKey, bool, error) {
	return LegacyKeyWithUsernamePasswordContext(context.Background(), username, password)
}

// LegacyKeyWithUsernamePasswordContext is LegacyKeyWithUsernamePassword under
// a context, which cancels the key derivation as it does for
// BuildParametersWithUsernamePasswordContext.
func LegacyKeyWithUsernamePasswordContext(ctx context.Context, username string, password []byte) (crypto.PrivKey, bool, error) {
	return legacyKeyWithUsernamePassword(ctx, username, password, scryptCostN(), DefaultScryptR, DefaultScryptP)
}

// legacyKeyWithUsernamePassword is LegacyKeyWithUsernamePassword with explicit
// scrypt settings.
func legacyKeyWithUsernamePassword(ctx context.Context, username string, password []byte, n, r, p uint32) (crypto.PrivKey, bool, error) {
	// Only credentials the legacy builds hashed wrong have a legacy key.
	if !HasLegacyKey(username, password) {
		return nil, false, nil
	}

	// Derive the legacy salt and password key, then run the same scrypt.
	var salt [saltLen]byte
	var passKey [32]byte
	defer scrub.Scrub(passKey[:])
	blake3legacy.DeriveKey(saltContext, []byte(username), salt[:])
	blake3legacy.DeriveKey(passphraseContext, password, passKey[:])
	privKey, err := deriveKeyFromPassKey(ctx, &Parameters{
		Salt:    salt[:],
		ScryptN: n,
		ScryptR: r,
		ScryptP: p,
	}, &passKey)
	if err != nil {
		return nil, false, err
	}
	return privKey, true, nil
}

// deriveKey derives an Ed25519 private key from parameters and password.
func deriveKey(ctx context.Context, params *Parameters, password []byte) (crypto.PrivKey, error) {
	// Derive the password key before passing it to scrypt.
	var passKey [32]byte
	defer scrub.Scrub(passKey[:])
	blake3.DeriveKey(passphraseContext, password, passKey[:])
	return deriveKeyFromPassKey(ctx, params, &passKey)
}

// deriveKeyFromPassKey derives an Ed25519 private key from parameters and the
// password key.
func deriveKeyFromPassKey(ctx context.Context, params *Parameters, passKey *[32]byte) (crypto.PrivKey, error) {
	// Reject parameters outside the accepted KDF bounds.
	if err := params.Validate(); err != nil {
		return nil, err
	}

	// Resolve default KDF parameters when the record omits them.
	n := params.GetScryptN()
	if n == 0 {
		n = DefaultScryptN
	}
	r := int(params.GetScryptR())
	if r == 0 {
		r = DefaultScryptR
	}
	p := int(params.GetScryptP())
	if p == 0 {
		p = DefaultScryptP
	}

	// Run scrypt with the persisted salt and resolved parameters.
	seed, err := scryptKey(ctx, passKey[:], params.GetSalt(), 1<<n, r, p, 32)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, errors.Wrap(err, "scrypt key derivation")
	}
	defer scrub.Scrub(seed)

	// Turn the derived seed into the Ed25519 private key.
	privKey, _, err := crypto.GenerateEd25519Key(bytes.NewReader(seed))
	if err != nil {
		return nil, errors.Wrap(err, "generate ed25519 key from seed")
	}
	return privKey, nil
}

// Validate validates the parameters.
func (p *Parameters) Validate() error {
	// Validate the salt length and each KDF cost parameter against its bound.
	if len(p.GetSalt()) != saltLen {
		return errors.Errorf("expected salt len %d but got %d", saltLen, len(p.GetSalt()))
	}
	if n := p.GetScryptN(); n > MaxScryptN {
		return errors.Errorf("scrypt n %d exceeds maximum %d", n, MaxScryptN)
	}
	if r := p.GetScryptR(); r > MaxScryptR {
		return errors.Errorf("scrypt r %d exceeds maximum %d", r, MaxScryptR)
	}
	if sp := p.GetScryptP(); sp > MaxScryptP {
		return errors.Errorf("scrypt p %d exceeds maximum %d", sp, MaxScryptP)
	}
	return nil
}

// _ is a type assertion.
var _ auth_method.Parameters = (*Parameters)(nil)
