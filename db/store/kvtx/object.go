package store_kvtx

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	"github.com/s4wave/spacewave/db/object"
	object_store "github.com/s4wave/spacewave/db/object/store"
)

// AccessObjectStore accesses an object store by ID.
func (k *KVTx) AccessObjectStore(ctx context.Context, id string, released func()) (object.ObjectStore, func(), error) {
	prefix := k.kvkey.GetObjectStorePrefixByID(id)
	return kvtx_prefixer.NewPrefixer(k.store, prefix), func() {}, nil
}

// DeleteObjectStore deletes a object store and all contents by ID.
func (k *KVTx) DeleteObjectStore(ctx context.Context, id string) error {
	prefix := k.kvkey.GetObjectStorePrefixByID(id)
	return purge(ctx, kvtx_prefixer.NewPrefixer(k.store, prefix))
}

// purge purges the object store.
func purge(ctx context.Context, store kvtx.Store) error {
	// Open a write transaction covering the object store's contents.
	t, err := store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer t.Discard()

	// List the keys before deleting any. A store's scan may skip keys when the
	// transaction changes underneath it, which would leave them stored.
	var keys [][]byte
	err = t.ScanPrefixKeys(ctx, nil, func(key []byte) error {
		keys = append(keys, bytes.Clone(key))
		return nil
	})
	if err != nil {
		return err
	}

	// Delete every key, all in the one transaction, so a failure leaves the
	// object store whole.
	for _, key := range keys {
		if err := t.Delete(ctx, key); err != nil {
			return err
		}
	}

	return t.Commit(ctx)
}

// _ is a type assertion
var _ object_store.Store = (*KVTx)(nil)
