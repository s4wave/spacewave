package packcopy

import "github.com/s4wave/spacewave/db/block"

// TypedRef is a ref with the type of the block it identifies.
type TypedRef struct {
	// Ref is the child.
	Ref *block.BlockRef
	// Type is the child's type, nil when unknown.
	Type any
}
