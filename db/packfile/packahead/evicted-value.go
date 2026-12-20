package packahead

import "context"

// EvictedValue is a value an eviction hands off before it unlinks its pack.
type EvictedValue struct {
	// Block is the value's key and its bytes as the pack holds them.
	Block
	// Read is set when Get or MarkRead touched the value since its write.
	Read bool
}

// Handoff takes one batch of the values an eviction hands off, and may keep
// them past its return. It returns once it no longer needs the pack: the
// eviction unlinks the pack after the last batch. An error stops the
// hand-off but not the eviction.
type Handoff func(ctx context.Context, values []EvictedValue) error
