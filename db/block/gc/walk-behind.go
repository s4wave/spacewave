package block_gc

import "github.com/s4wave/spacewave/db/block"

// WalkBehind names the slice that kept a walk behind its writers.
type WalkBehind struct {
	// Phase is the phase the walk stopped in.
	Phase WalkPhase
	// Block is the first block of the slice that stayed behind, or nil if
	// its key cannot be read. The walk resumes at it.
	Block *block.BlockRef
	// After is the last block the phase finished before Block, or nil when
	// none was.
	After *block.BlockRef
	// Wide is set when Block is checked alone, across views, since more
	// edges name it than one view holds.
	Wide bool
}
