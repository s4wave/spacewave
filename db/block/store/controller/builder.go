package block_store_controller

import (
	"context"

	"github.com/aperturerobotics/util/refcount"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_vlogger "github.com/s4wave/spacewave/db/block/store/vlogger"
	"github.com/sirupsen/logrus"
)

// BlockStoreBuilder builds a block store.
//
// returns the store and an optional release function
// can return nil to indicate not found.
type BlockStoreBuilder = refcount.RefCountResolver[block_store.Store]

// NewBlockStoreBuilder creates a new BlockStoreBuilder with a static block store.
func NewBlockStoreBuilder(store block_store.Store) BlockStoreBuilder {
	return func(ctx context.Context, released func()) (block_store.Store, func(), error) {
		if store == nil {
			return nil, nil, nil
		}
		return store, nil, nil
	}
}

// WrapValidateBlockStoreBuilder wraps a BlockStoreBuilder to reject a built
// store with an empty id with ErrBlockStoreIDEmpty, releasing the store.
//
// Consumers of LookupBlockStore key stores by id, so the Controller checks the
// id here instead of publishing a store no bucket could address.
func WrapValidateBlockStoreBuilder(builder BlockStoreBuilder) BlockStoreBuilder {
	return func(ctx context.Context, released func()) (block_store.Store, func(), error) {
		// Build the store, then check the id before the Controller publishes it.
		st, rel, err := builder(ctx, released)
		if err != nil || st == nil {
			return st, rel, err
		}
		if err := block_store.ValidateID(st.GetID()); err != nil {
			if rel != nil {
				rel()
			}
			return nil, nil, err
		}
		return st, rel, nil
	}
}

// WrapVerboseBlockStoreBuilder wraps a BlockStoreBuilder to be verbose.
func WrapVerboseBlockStoreBuilder(le *logrus.Entry, builder BlockStoreBuilder) BlockStoreBuilder {
	return func(ctx context.Context, released func()) (block_store.Store, func(), error) {
		st, rel, err := builder(ctx, released)
		if err == nil && st != nil {
			st = block_store_vlogger.NewVLoggerStore(le, st)
		}
		return st, rel, err
	}
}
