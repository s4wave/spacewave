package block_gc

// BlockBytes counts stored blocks and the bytes the Volume stores for them.
type BlockBytes struct {
	// Blocks counts the blocks.
	Blocks uint64
	// Bytes sums their stored sizes.
	Bytes uint64
	// BigBytes sums the stored sizes of those of UsageBigBlock or more.
	BigBytes uint64
}
