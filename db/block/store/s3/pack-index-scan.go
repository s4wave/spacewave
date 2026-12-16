package block_store_s3

import (
	"context"

	"github.com/s4wave/spacewave/db/kvtx"
)

// ScanIndexedBlocks calls fn with each block the pack index places, in key
// order, from one read transaction of index. index is a store's pack index
// under its PackIndexPrefix, as PackStoreOptions.Index takes it. It only
// reads.
//
// tail is the last block.BlockDigestTailLen bytes of the block's pack index
// key (packfile.BlockKey), which is all an h row keeps of it. It is valid
// only during the call. size is the block's bytes when the row records its
// extent, and 0 when it does not. A malformed row is skipped.
func ScanIndexedBlocks(ctx context.Context, index kvtx.Store, fn func(tail []byte, size uint32) error) error {
	// Read the h rows from one snapshot.
	tx, err := index.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	it := tx.Iterate(ctx, []byte(indexHashPrefix), false, false)
	defer it.Close()
	for it.Next() {
		// Skip a key that is not an h row's.
		key := it.Key()
		if len(key) != len(indexHashPrefix)+indexKeyBytes {
			continue
		}
		value, err := it.Value()
		if err != nil {
			return err
		}
		v, ok := parseHashValue(value)
		if !ok {
			continue
		}
		if err := fn(key[len(indexHashPrefix):], v.size); err != nil {
			return err
		}
	}
	return it.Err()
}
