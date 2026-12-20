package block_gc

// UsageTally is what one walk, or the union of a group of walks, reached.
type UsageTally struct {
	// Reached counts the stored blocks reached.
	Reached BlockBytes
	// Only counts the stored blocks reached that no other walk or group of
	// the same set reached.
	Only BlockBytes
	// Absent counts the blocks reached that the Volume does not store.
	Absent uint64
}
