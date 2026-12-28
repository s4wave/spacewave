package packcopy

import "github.com/s4wave/spacewave/db/block"

// CheckedBlock is a block a pass read, for its Check.
type CheckedBlock struct {
	// Ref is the block.
	Ref *block.BlockRef
	// Stored is the block as its source served it, with its bytes verified.
	Stored *block.StoredBlock
	// Decoded holds the refs its bytes name, nil when it has no type or its
	// type does not decode it.
	Decoded *Decoded
}
