package world_block

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
)

// SetColdDecodes keeps an engine opened on cursor from sharing decoded blocks
// between its transactions, so a test that counts or withholds block reads sees
// each read a transaction needs, whatever an earlier one decoded.
func SetColdDecodes(tb testing.TB, cursor *bucket_lookup.Cursor) {
	tb.Helper()
	cold, err := block.NewDecodedBlockCacheWithOptions(block.DecodedBlockCacheOptions{Disabled: true})
	if err != nil {
		tb.Fatal(err)
	}
	cursor.SetDecodedBlockCache(cold)
}
