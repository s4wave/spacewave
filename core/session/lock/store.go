package session_lock

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/object"
)

// SessionLockMode identifies how a session private key is protected at rest.
type SessionLockMode int32

const (
	// SessionLockMode_AUTO_UNLOCK is encrypted with a volume-derived key.
	SessionLockMode_AUTO_UNLOCK SessionLockMode = 0
	// SessionLockMode_PIN_ENCRYPTED is encrypted with a PIN-derived key.
	SessionLockMode_PIN_ENCRYPTED SessionLockMode = 1
)

// SuffixPK and the other suffixes define ObjectStore key suffixes.
var (
	SuffixPK         = []byte("/pk")
	SuffixEnvelope   = []byte("/env")
	SuffixLocked     = []byte("/locked")
	SuffixLockKey    = []byte("/lock-key")
	SuffixLockParams = []byte("/lock-params")
	SuffixSetupDone  = []byte("/setup-done")
)

// MakeKey constructs an ObjectStore key from a session ID and suffix.
func MakeKey(sessionID string, suffix []byte) []byte {
	return append([]byte(sessionID), suffix...)
}

// ReadLockMode checks the ObjectStore to determine the lock mode.
// Returns PIN_ENCRYPTED if lock-params exists, AUTO_UNLOCK otherwise.
func ReadLockMode(ctx context.Context, objStore object.ObjectStore, sessionID string) (SessionLockMode, error) {
	mode := SessionLockMode_AUTO_UNLOCK
	err := kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			_, found, err := tx.Get(ctx, MakeKey(sessionID, SuffixLockParams))
			if err != nil {
				return err
			}
			if found {
				mode = SessionLockMode_PIN_ENCRYPTED
			}
			return nil
		},
	)
	return mode, err
}

// ReadAutoUnlockKey reads the encrypted privkey for auto-unlock mode.
func ReadAutoUnlockKey(ctx context.Context, objStore object.ObjectStore, sessionID string) ([]byte, bool, error) {
	var (
		data  []byte
		found bool
	)
	err := kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			var err error
			data, found, err = tx.Get(ctx, MakeKey(sessionID, SuffixPK))
			return err
		},
	)
	return data, found, err
}

// ReadPINLockFiles reads the encrypted privkey, encrypted symkey, and lock
// config.
func ReadPINLockFiles(ctx context.Context, objStore object.ObjectStore, sessionID string) (encPriv, encSymKey []byte, config *LockConfig, err error) {
	err = kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			// Read the session private key encrypted by the PIN lock.
			var found bool
			encPriv, found, err = tx.Get(ctx, MakeKey(sessionID, SuffixLocked))
			if err != nil || !found {
				return err
			}

			// Read the encrypted symmetric key that protects the session private key.
			encSymKey, found, err = tx.Get(ctx, MakeKey(sessionID, SuffixLockKey))
			if err != nil || !found {
				return err
			}

			// Read the persisted PIN derivation parameters.
			var configData []byte
			configData, found, err = tx.Get(ctx, MakeKey(sessionID, SuffixLockParams))
			if err != nil || !found {
				return err
			}

			// Decode the PIN derivation parameters for unlocking the session.
			config = &LockConfig{}
			return config.UnmarshalVT(configData)
		},
	)
	return
}

// StoreAutoUnlock encrypts the session key PEM with the storage key and persists
// it in auto-unlock mode, replacing any PIN lock. The caller scrubs privPEM.
func StoreAutoUnlock(ctx context.Context, objStore object.ObjectStore, sessionID string, storageKey [32]byte, privPEM []byte) error {
	encPriv, err := EncryptAutoUnlock(storageKey, privPEM)
	if err != nil {
		return errors.Wrap(err, "encrypt session key")
	}
	return errors.Wrap(WriteAutoUnlock(ctx, objStore, sessionID, encPriv), "write auto-unlock key")
}

// StorePINLock encrypts the session key PEM with the PIN and persists it in PIN
// mode, replacing the auto-unlock key. The caller scrubs privPEM and pin.
func StorePINLock(ctx context.Context, objStore object.ObjectStore, sessionID string, privPEM, pin []byte) error {
	encPriv, encSymKey, config, err := CreatePINLock(privPEM, pin)
	if err != nil {
		return errors.Wrap(err, "encrypt session key")
	}
	return errors.Wrap(WritePINLock(ctx, objStore, sessionID, encPriv, encSymKey, config), "write pin lock")
}

// WriteAutoUnlock writes the encrypted privkey for auto-unlock mode and deletes
// any PIN lock files.
func WriteAutoUnlock(ctx context.Context, objStore object.ObjectStore, sessionID string, encPriv []byte) error {
	return kvtx.RunTransaction(ctx, true,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, true)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			if err := tx.Set(ctx, MakeKey(sessionID, SuffixPK), encPriv); err != nil {
				return err
			}
			for _, suffix := range [][]byte{SuffixLocked, SuffixLockKey, SuffixLockParams} {
				if err := tx.Delete(ctx, MakeKey(sessionID, suffix)); err != nil {
					return err
				}
			}
			return nil
		},
	)
}

// WritePINLock writes PIN-encrypted lock files and deletes the auto-unlock /pk
// file.
func WritePINLock(ctx context.Context, objStore object.ObjectStore, sessionID string, encPriv, encSymKey []byte, config *LockConfig) error {
	configBytes, err := config.MarshalVT()
	if err != nil {
		return err
	}

	return kvtx.RunTransaction(ctx, true,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, true)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			if err := tx.Set(ctx, MakeKey(sessionID, SuffixLocked), encPriv); err != nil {
				return err
			}
			if err := tx.Set(ctx, MakeKey(sessionID, SuffixLockKey), encSymKey); err != nil {
				return err
			}
			if err := tx.Set(ctx, MakeKey(sessionID, SuffixLockParams), configBytes); err != nil {
				return err
			}
			return tx.Delete(ctx, MakeKey(sessionID, SuffixPK))
		},
	)
}

// WriteEnvelope writes the Shamir envelope bytes to ObjectStore.
func WriteEnvelope(ctx context.Context, objStore object.ObjectStore, sessionID string, envData []byte) error {
	return kvtx.RunTransaction(ctx, true,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, true)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			return tx.Set(ctx, MakeKey(sessionID, SuffixEnvelope), envData)
		},
	)
}
