package provider_transfer

import (
	"bytes"
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	session_lock "github.com/s4wave/spacewave/core/session/lock"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/volume"
	volume_store "github.com/s4wave/spacewave/db/volume/store"
)

// TransferKeypair copies the peer private key from source volume to target volume.
// After this call the target volume has the same peer identity as the source.
func TransferKeypair(ctx context.Context, source, target volume.Volume) error {
	// Load the source volume peer and its private identity key.
	sourcePeer, err := source.GetPeer(ctx, true)
	if err != nil {
		return errors.Wrap(err, "get source peer")
	}
	privKey, err := sourcePeer.GetPrivKey(ctx)
	if err != nil {
		return errors.Wrap(err, "get source private key")
	}

	// Require key storage on the target volume before copying the identity.
	targetStore, ok := target.(volume_store.Store)
	if !ok {
		return errors.New("target volume does not support key storage")
	}
	return targetStore.StorePeerPriv(ctx, privKey)
}

// RekeyAutoUnlockSessions re-encrypts auto-unlock session keys stored under
// objectStoreID on target from target's current volume peer key to source's
// volume peer key, then copies source's peer keypair onto target.
func RekeyAutoUnlockSessions(
	ctx context.Context,
	b bus.Bus,
	objectStoreID string,
	source, target volume.Volume,
) error {
	// Derive the old storage key from the target volume's current peer key.
	oldPeer, err := target.GetPeer(ctx, true)
	if err != nil {
		return errors.Wrap(err, "get target peer")
	}
	oldPriv, err := oldPeer.GetPrivKey(ctx)
	if err != nil {
		return errors.Wrap(err, "get target private key")
	}
	oldStorageKey, err := session_lock.DeriveStorageKey(oldPriv)
	if err != nil {
		return errors.Wrap(err, "derive old storage key")
	}
	defer scrub.Scrub(oldStorageKey[:])

	// Derive the new storage key from the source volume's peer key.
	newPeer, err := source.GetPeer(ctx, true)
	if err != nil {
		return errors.Wrap(err, "get source peer")
	}
	newPriv, err := newPeer.GetPrivKey(ctx)
	if err != nil {
		return errors.Wrap(err, "get source private key")
	}
	newStorageKey, err := session_lock.DeriveStorageKey(newPriv)
	if err != nil {
		return errors.Wrap(err, "derive new storage key")
	}
	defer scrub.Scrub(newStorageKey[:])

	// Mount the target session object store and re-encrypt each auto-unlock key.
	if b != nil && objectStoreID != "" {
		handle, _, diRef, err := volume.ExBuildObjectStoreAPI(ctx, b, false, objectStoreID, target.GetID(), nil)
		if err != nil {
			return errors.Wrap(err, "mount target session object store")
		}
		defer diRef.Release()
		if err := rekeyAutoUnlockStore(ctx, handle.GetObjectStore(), oldStorageKey, newStorageKey); err != nil {
			return err
		}
	}

	// Copy the source volume identity onto the target volume.
	return TransferKeypair(ctx, source, target)
}

// rekeyAutoUnlockStore re-encrypts every auto-unlock /pk entry in objStore. It
// keeps an entry that newStorageKey already opens, so a transfer that failed
// after an earlier call can run again.
func rekeyAutoUnlockStore(
	ctx context.Context,
	objStore interface {
		NewTransaction(ctx context.Context, rw bool) (kvtx.Tx, error)
	},
	oldStorageKey, newStorageKey [32]byte,
) error {
	// Collect all auto-unlock entries in a read transaction first.
	type entry struct {
		key []byte
		val []byte
	}
	var entries []entry
	if err := kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			it := tx.Iterate(ctx, nil, true, false)
			defer it.Close()
			for it.Next(); it.Valid(); it.Next() {
				key := it.Key()
				if !bytes.HasSuffix(key, session_lock.SuffixPK) {
					continue
				}
				val, err := it.Value()
				if err != nil {
					return err
				}
				entries = append(entries, entry{
					key: bytes.Clone(key),
					val: bytes.Clone(val),
				})
			}
			return it.Err()
		},
	); err != nil {
		return errors.Wrap(err, "scan target auto-unlock keys")
	}
	if len(entries) == 0 {
		return nil
	}

	// Re-encrypt each auto-unlock key under newStorageKey in one transaction.
	return kvtx.RunTransaction(ctx, true,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, true)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			for _, e := range entries {
				plain, err := session_lock.DecryptAutoUnlock(oldStorageKey, e.val)
				if err != nil {
					if done, doneErr := session_lock.DecryptAutoUnlock(newStorageKey, e.val); doneErr == nil {
						scrub.Scrub(done)
						continue
					}
					return errors.Wrap(err, "decrypt target auto-unlock key")
				}
				enc, err := session_lock.EncryptAutoUnlock(newStorageKey, plain)
				scrub.Scrub(plain)
				if err != nil {
					return errors.Wrap(err, "encrypt target auto-unlock key")
				}
				if err := tx.Set(ctx, e.key, enc); err != nil {
					return err
				}
			}
			return nil
		},
	)
}
