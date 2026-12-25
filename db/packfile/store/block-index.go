package store

// blockExtent is the packfile byte interval [off, end) of one block value.
type blockExtent struct {
	off, end int64
}

// blockIndex is the validated index of one pack: a block key to value extent
// lookup, and the entries in payload offset order for window planning.
//
// Invariant: an implementation holds exactly the entries of the pack's kvfile
// index tail, so find returns the extent of the entry the tail holds for the
// key and reports not found exactly when it has none, and the offset order is
// the order slices.SortFunc by offset gives the entries in key order.
//
// Methods are called under the reader lock and never mutate the index.
type blockIndex interface {
	// cost returns the resident bytes charged to the index budget.
	cost() int64
	// find returns the extent of the block stored under key.
	find(key []byte) (blockExtent, bool)
	// len returns the number of blocks in the index.
	len() int
	// seekEnd returns the first offset-order position whose extent ends after
	// start, or len() when none does.
	seekEnd(start int64) int
	// seekOffset returns the first offset-order position at or after off, or
	// len() when none is.
	seekOffset(off int64) int
	// atOffset returns the block key and extent at an offset-order position
	// below len(). The key is read-only and valid while the index is.
	atOffset(pos int) ([]byte, blockExtent)
}
