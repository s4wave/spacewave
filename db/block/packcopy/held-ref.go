package packcopy

import "github.com/s4wave/spacewave/db/block"

// HeldRef is a held-only ref, which a walk does not follow since its block
// belongs to another bucket.
type HeldRef struct {
	// Block is the block that holds the ref.
	Block *block.BlockRef
	// Target is the block it names.
	Target *block.BlockRef
}
