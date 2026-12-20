package packahead

// EvictResult counts what one eviction handed off.
type EvictResult struct {
	// Handed counts the values Handoff took.
	Handed int
	// HandedBytes is the size of the values Handoff took.
	HandedBytes int64
	// HandoffErr is the failure that stopped the hand-off early: a read of
	// the pack or Handoff's own error. The eviction went on regardless.
	HandoffErr error
}
