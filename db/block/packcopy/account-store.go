package packcopy

import (
	"bytes"
	"cmp"
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
)

// preservedAccountPrefixes are the account-store key prefixes copied verbatim
// from the source snapshot into the new SQLite account store.
var preservedAccountPrefixes = [][]byte{
	[]byte("h/priv"),
	[]byte("so/"),
}

// accountKeyPrefix begins the rows that hold a Volume's private key.
var accountKeyPrefix = []byte("h/priv")

// PreserveAccountRows makes the h/priv and so/ rows of dst those of src, so the
// rebuilt account store keeps its private identity and shared-object metadata.
// It refuses a src without a private key. The rows are few and small, so one
// transaction holds them.
func PreserveAccountRows(ctx context.Context, src kvtx.Store, dst kvtx.TxOps) (int, error) {
	// Read the source in one snapshot, and check it is an account's.
	rtx, err := src.NewTransaction(ctx, false)
	if err != nil {
		return 0, err
	}
	defer rtx.Discard()
	if held, err := holdsPrefix(ctx, rtx, accountKeyPrefix); err != nil || !held {
		return 0, cmp.Or(err, errors.New("the account source holds no private key"))
	}

	// Replace the rows of each prefix.
	total := 0
	for _, prefix := range preservedAccountPrefixes {
		// Collect the old keys first, since a scan must not see its deletes.
		var old [][]byte
		if err := dst.ScanPrefixKeys(ctx, prefix, func(key []byte) error {
			old = append(old, bytes.Clone(key))
			return nil
		}); err != nil {
			return 0, err
		}
		for _, key := range old {
			if err := dst.Delete(ctx, key); err != nil {
				return 0, err
			}
		}

		// Write the source's.
		if err := rtx.ScanPrefix(ctx, prefix, func(key, value []byte) error {
			total++
			return dst.Set(ctx, bytes.Clone(key), bytes.Clone(value))
		}); err != nil {
			return 0, errors.Wrapf(err, "preserve %q rows", string(prefix))
		}
	}
	return total, nil
}

// holdsPrefix reports whether tx holds a key under prefix.
func holdsPrefix(ctx context.Context, tx kvtx.TxOps, prefix []byte) (bool, error) {
	it := tx.Iterate(ctx, prefix, true, false)
	defer it.Close()
	return it.Next(), it.Err()
}

// RecordChildLists writes collector child-list records into dst for every
// block in batch so Volume GC and continuous pack reclaim can track liveness
// immediately on the rebuilt world/v3/ store. It refuses a store a Volume has
// used, in the transaction that writes.
func RecordChildLists(ctx context.Context, dst kvtx.Store, batch []*block.PutBatchEntry) error {
	// Nothing to write for an empty batch.
	if dst == nil || len(batch) == 0 {
		return nil
	}

	// Commit all child lists of this pack in one write transaction.
	return kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
		return dst.NewTransaction(ctx, true)
	}, func(ctx context.Context, tx kvtx.Tx) error {
		rec := volume_kvtx.OpenRecords(tx)
		if err := volume_kvtx.CheckRebuilding(ctx, rec); err != nil {
			return err
		}
		for _, entry := range batch {
			if entry == nil || entry.Ref.GetEmpty() {
				continue
			}
			if err := rec.PutChildren(ctx, entry.Ref, entry.Refs); err != nil {
				return err
			}
		}
		return nil
	})
}
