package packcopy

import (
	"bytes"
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
)

const (
	// accountCopyBatchKeys bounds keys written per SQLite transaction when
	// preserving h/priv and so/ rows.
	accountCopyBatchKeys = 2048
)

// preservedAccountPrefixes are the account-store key prefixes copied verbatim
// from the source snapshot into the new SQLite account store.
var preservedAccountPrefixes = [][]byte{
	[]byte("h/priv"),
	[]byte("so/"),
}

// PreserveAccountRows copies every h/priv and so/ row from src into dst in
// bounded write transactions so the rebuilt account store keeps its private
// identity and shared-object metadata intact.
func PreserveAccountRows(ctx context.Context, src, dst kvtx.Store) (int, error) {
	// Stream each preserved prefix from src and write to dst in batches.
	total := 0
	for _, prefix := range preservedAccountPrefixes {
		n, err := copyPrefixRows(ctx, src, dst, prefix)
		if err != nil {
			return total, errors.Wrapf(err, "preserve %q rows", string(prefix))
		}
		total += n
	}
	return total, nil
}

// kvPair holds one key-value pair buffered for a batched copy commit.
type kvPair struct {
	key   []byte
	value []byte
}

// copyPrefixRows streams prefix from src into dst in accountCopyBatchKeys
// write transactions.
func copyPrefixRows(ctx context.Context, src, dst kvtx.Store, prefix []byte) (int, error) {
	// Open a single read snapshot on src.
	rtx, err := src.NewTransaction(ctx, false)
	if err != nil {
		return 0, err
	}
	defer rtx.Discard()

	// Prepare the batched write flush closure.
	var batch []kvPair
	written := 0
	flush := func() error {
		// Commit the buffered key-value pairs in one transaction.
		if len(batch) == 0 {
			return nil
		}
		err := kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
			return dst.NewTransaction(ctx, true)
		}, func(ctx context.Context, wtx kvtx.Tx) error {
			for _, p := range batch {
				if err := wtx.Set(ctx, p.key, p.value); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		written += len(batch)
		batch = batch[:0]
		return nil
	}

	// Scan prefix and flush in bounded slices.
	err = rtx.ScanPrefix(ctx, prefix, func(key, value []byte) error {
		batch = append(batch, kvPair{
			key:   bytes.Clone(key),
			value: bytes.Clone(value),
		})
		if len(batch) >= accountCopyBatchKeys {
			return flush()
		}
		return nil
	})
	if err != nil {
		return written, err
	}
	if err := flush(); err != nil {
		return written, err
	}
	return written, nil
}

// RecordChildLists writes collector child-list records into dst for every
// block in batch so Volume GC and continuous pack reclaim can track liveness
// immediately on the rebuilt world/v3/ store.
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
