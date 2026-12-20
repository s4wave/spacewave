package block_gc

// UsageRefGroup is the union of what one group of refs reached.
type UsageRefGroup struct {
	// Group is the name the group's refs share.
	Group string
	// Refs counts the group's refs.
	Refs int
	// Tally is the union of its refs' walks. Only counts blocks no other
	// group's refs reached.
	Tally UsageTally
}
