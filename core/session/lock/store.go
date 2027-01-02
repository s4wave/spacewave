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

var (
	// SuffixPK stores the auto-unlock private key ciphertext.
	SuffixPK = []byte("/pk")
	// SuffixEnvelope stores the auto-unlock key envelope.
	SuffixEnvelope = []byte("/env")
	// SuffixLocked stores the PIN-encrypted session payload.
	SuffixLocked = []byte("/locked")
	// SuffixLockKey stores the PIN-wrapped symmetric key.
	SuffixLockKey = []byte("/lock-key")
	// SuffixLockParams stores the PIN KDF parameters.
	SuffixLockParams = []byte("/lock-params")
	// SuffixSetupDone marks that initial lock setup has completed.
	SuffixSetupDone = []byte("/setup-done")
)

// MakeKey constructs an ObjectStore key from a session ID and suffix.
func MakeKey(sessionID string, suffix []byte) []byte {
	return append([]byte(sessionID), suffix...)
}

// ReadLockMode checks the ObjectStore to determine the lock mode.
// Returns PIN_ENCRYPTED if a complete PIN lock exists, AUTO_UNLOCK when only
// /pk or no lock files exist, and ErrDamagedLock when PIN lock files are
// incomplete or conflict with /pk.
func ReadLockMode(ctx context.Context, objStore object.ObjectStore, sessionID string) (SessionLockMode, error) {
	mode := SessionLockMode_AUTO_UNLOCK
	err := kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			// Inspect every lock key in one transaction to detect partial states.
			_, hasPK, err := tx.Get(ctx, MakeKey(sessionID, SuffixPK))
			if err != nil {
				return err
			}
			_, hasLocked, err := tx.Get(ctx, MakeKey(sessionID, SuffixLocked))
			if err != nil {
				return err
			}
			_, hasLockKey, err := tx.Get(ctx, MakeKey(sessionID, SuffixLockKey))
			if err != nil {
				return err
			}
			_, hasParams, err := tx.Get(ctx, MakeKey(sessionID, SuffixLockParams))
			if err != nil {
				return err
			}

			// Require either a complete PIN set without /pk or no PIN files at all.
			if hasParams {
				if hasPK || !hasLocked || !hasLockKey {
					return ErrDamagedLock
				}
				mode = SessionLockMode_PIN_ENCRYPTED
				return nil
			}
			if hasLocked || hasLockKey {
				return ErrDamagedLock
			}
			mode = SessionLockMode_AUTO_UNLOCK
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
// config. Returns (nil, nil, nil, nil) when no PIN lock files exist, and
// ErrDamagedLock when only a subset exists or parameters are invalid.
func ReadPINLockFiles(ctx context.Context, objStore object.ObjectStore, sessionID string) (encPriv, encSymKey []byte, config *LockConfig, err error) {
	err = kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			// Reset outputs for each transaction retry.
			encPriv, encSymKey, config = nil, nil, nil

			// Read all three PIN lock files in one transaction.
			var lockedFound, keyFound, paramsFound bool
			var lockedData, symKeyData, configData []byte
			lockedData, lockedFound, err = tx.Get(ctx, MakeKey(sessionID, SuffixLocked))
			if err != nil {
				return err
			}
			symKeyData, keyFound, err = tx.Get(ctx, MakeKey(sessionID, SuffixLockKey))
			if err != nil {
				return err
			}
			configData, paramsFound, err = tx.Get(ctx, MakeKey(sessionID, SuffixLockParams))
			if err != nil {
				return err
			}

			// Report absence when none exist and damaged when only a subset exists.
			if !lockedFound && !keyFound && !paramsFound {
				return nil
			}
			if !lockedFound || !keyFound || !paramsFound {
				return ErrDamagedLock
			}

			// Decode and validate the PIN derivation parameters.
			parsed := &LockConfig{}
			if err := parsed.UnmarshalVT(configData); err != nil {
				return errors.Wrap(ErrDamagedLock, err.Error())
			}
			if len(parsed.Salt) == 0 || parsed.ScryptN > MaxScryptN {
				return ErrDamagedLock
			}
			encPriv, encSymKey, config = lockedData, symKeyData, parsed
			return nil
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
