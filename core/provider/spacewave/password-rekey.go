package provider_spacewave

import (
	"context"
	"os"

	"github.com/pkg/errors"
	auth_method_password "github.com/s4wave/spacewave/auth/method/password"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// LegacyPasswordRekeyEnv turns off the legacy password re-key when set to
// "off" at startup.
//
// With the re-key on, a password login that succeeds only through the key
// Spacewave browser builds compiled by GoScript v0.5.5 derived moves the
// account to the current key (RekeyLegacyPassword). With it off, such a login
// keeps working through the legacy key and the account keeps it, as before.
// A browser build reads it from globalThis.BLDR_RUNTIME_WASM_ENV, which the
// document merges into the runtime's environment before Go starts.
const LegacyPasswordRekeyEnv = "SPACEWAVE_LEGACY_PASSWORD_REKEY"

// legacyPasswordRekeyOff selects LegacyPasswordRekeyEnv's old behavior. It is
// read once, at startup.
var legacyPasswordRekeyOff = os.Getenv(LegacyPasswordRekeyEnv) == "off"

// LoginWithPasswordKey calls login with privKey, the current key for username
// and password. When the cloud rejects it with ErrUnknownEntity and Spacewave
// browser builds compiled by GoScript v0.5.5 derived a different key from the
// same credentials, it calls login again with that key, so an account those
// builds created still logs in. It returns that legacy key when it is the one
// that logged in, for the caller to pass to RekeyLegacyPassword with the
// account ID, and nil otherwise. The cloud accepts only a key the account
// stores. Never use it to create an account or add a keypair.
//
// onLegacyRetry, when set, runs once before the legacy key is derived, so a
// caller can report that the login entered its retry. Deriving the legacy key
// costs as much as deriving privKey did, and stops when ctx is canceled.
func LoginWithPasswordKey[T any](
	ctx context.Context,
	username string,
	password []byte,
	privKey crypto.PrivKey,
	onLegacyRetry func(),
	login func(privKey crypto.PrivKey, peerID peer.ID) (T, error),
) (T, crypto.PrivKey, error) {
	// Log in with the current key.
	var zero T
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return zero, nil, errors.Wrap(err, "derive peer id")
	}
	res, err := login(privKey, peerID)
	if !errors.Is(err, ErrUnknownEntity) {
		return res, nil, err
	}

	// Credentials the legacy builds hashed like the current ones have no
	// second key to try.
	if !auth_method_password.HasLegacyKey(username, password) {
		return res, nil, err
	}
	if onLegacyRetry != nil {
		onLegacyRetry()
	}

	// Retry with the legacy key.
	legacyPriv, _, lerr := auth_method_password.LegacyKeyWithUsernamePasswordContext(ctx, username, password)
	if lerr != nil {
		return zero, nil, errors.Wrap(lerr, "derive legacy entity keypair")
	}
	legacyPeerID, lerr := peer.IDFromPrivateKey(legacyPriv)
	if lerr != nil {
		return zero, nil, errors.Wrap(lerr, "derive legacy peer id")
	}
	res, err = login(legacyPriv, legacyPeerID)
	if err != nil {
		return zero, nil, err
	}
	return res, legacyPriv, nil
}

// RekeyLegacyPassword moves accountID from legacyPriv, the legacy key a
// password login just used, to currentPriv, the current key for the same
// credentials. A legacy key depends only on the password's length and its last
// 64-byte block, so a long password whose account keeps one falls to a small
// search. It adds the current key signed by the legacy key, then removes the
// legacy key signed by the current key; the cloud refuses the removal when the
// account's signature threshold needs more keys, and the account then keeps
// both. A nil legacyPriv, or LegacyPasswordRekeyEnv set to "off", does
// nothing.
//
// It returns the key the account now accepts for these credentials: currentPriv
// when legacyPriv is nil or the current key was added, and legacyPriv when the
// re-key is off or the add failed. A failure is logged and leaves the login as
// it is. A failed add leaves the account on the legacy key, so the next login
// tries again. A failed removal leaves both keys, and later logins succeed
// with the current key without retrying; removing the legacy key then takes a
// password change.
func (p *Provider) RekeyLegacyPassword(ctx context.Context, accountID string, legacyPriv, currentPriv crypto.PrivKey) crypto.PrivKey {
	// Skip logins that used the current key.
	if legacyPriv == nil {
		return currentPriv
	}
	if legacyPasswordRekeyOff {
		return legacyPriv
	}

	// Add the current key, then remove the legacy one.
	le := p.le.WithField("account-id", accountID)
	added, err := p.rekeyLegacyPassword(ctx, accountID, legacyPriv, currentPriv)
	if err != nil {
		le.WithError(err).Warn("legacy password re-key failed")
	} else {
		le.Info("moved account from its legacy password key")
	}
	if !added {
		return legacyPriv
	}
	return currentPriv
}

// rekeyLegacyPassword adds currentPriv to accountID and removes legacyPriv. It
// reports whether the account stores currentPriv.
//
// The login that used legacyPriv unlocked it in the account's entity key store
// and gave it to the mounted account's entity client. Once the cloud stores
// currentPriv, the store holds currentPriv too and the client signs with it,
// and the store locks legacyPriv whether or not its removal succeeds: the add
// signed by legacyPriv alone passed, so the account's threshold needs one key,
// and currentPriv signs every action on its own. A key the cloud may already
// have removed then never joins a signature set.
//
// A concurrent login with the same credentials may have re-keyed first. The
// cloud then refuses the add as keypair_exists, because it stores currentPriv,
// or as unknown_keypair, because the other re-key already removed legacyPriv
// after adding currentPriv. Both count as added.
func (p *Provider) rekeyLegacyPassword(ctx context.Context, accountID string, legacyPriv, currentPriv crypto.PrivKey) (bool, error) {
	// Derive both peer IDs.
	legacyPeerID, err := peer.IDFromPrivateKey(legacyPriv)
	if err != nil {
		return false, errors.Wrap(err, "derive legacy peer id")
	}
	currentPeerID, err := peer.IDFromPrivateKey(currentPriv)
	if err != nil {
		return false, errors.Wrap(err, "derive current peer id")
	}

	// Register the current key, signed by the legacy key the account stores.
	cli := NewEntityClientDirect(p.httpCli, p.endpoint, p.signingEnvPfx, legacyPriv, legacyPeerID)
	kp := &session.EntityKeypair{PeerId: currentPeerID.String(), AuthMethod: auth_method_password.MethodID}
	_, err = cli.AddKeypair(ctx, accountID, kp, []crypto.PrivKey{legacyPriv}, []string{legacyPeerID.String()})
	code := cloudErrorCode(err)
	if err != nil && code != "keypair_exists" && code != "unknown_keypair" {
		return false, errors.Wrap(err, "add current keypair")
	}

	// Sign with the current key from here on.
	store := p.GetEntityKeyStore(accountID)
	p.unlockEntityKey(accountID, currentPriv, currentPeerID)
	defer store.Lock(legacyPeerID)
	if code == "unknown_keypair" {
		return true, nil
	}

	// Remove the legacy key, signed by the key that replaces it.
	cli = NewEntityClientDirect(p.httpCli, p.endpoint, p.signingEnvPfx, currentPriv, currentPeerID)
	if _, err := cli.RemoveKeypair(ctx, accountID, legacyPeerID.String(), []crypto.PrivKey{currentPriv}, []string{currentPeerID.String()}); err != nil {
		return true, errors.Wrap(err, "remove legacy keypair")
	}
	return true, nil
}

// cloudErrorCode returns the cloud's error code in err, or "" when err carries
// none.
func cloudErrorCode(err error) string {
	var ce *cloudError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}
