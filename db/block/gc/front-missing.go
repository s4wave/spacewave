package block_gc

import "github.com/s4wave/spacewave/db/block"

// FrontMissing totals the front blocks one whole pass found absent.
type FrontMissing struct {
	// Count is the number of them.
	Count uint64
	// Sample names the first ones, in key order.
	Sample []*block.BlockRef
}
