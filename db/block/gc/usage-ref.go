package block_gc

import "github.com/s4wave/spacewave/db/block"

// UsageRef is a block to measure beside the named roots, such as the root of
// one object of a World.
type UsageRef struct {
	// Label names the ref in the report.
	Label string
	// Group names the set of refs the ref belongs to, such as its object's
	// type. RootUsage.RefGroups tallies each group's union.
	Group string
	// Ref is the block the walk starts at.
	Ref *block.BlockRef
	// Tally is what the walk reached. Only counts blocks no other ref
	// reached, regardless of the roots.
	Tally UsageTally
}
