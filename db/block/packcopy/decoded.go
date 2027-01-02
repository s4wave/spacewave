package packcopy

import (
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/refscan"
)

// Decoded is every ref a decoded block holds.
type Decoded struct {
	// Refs are the refs a walk follows, each with its type or nil.
	Refs []TypedRef
	// Held are the held-only refs, such as another bucket's root. They keep
	// their targets live and are recorded with the block, and no walk follows
	// them.
	Held []*block.BlockRef
	// Named are other hashes the block's bytes hold in the encoding of a ref.
	// Most are plain data. One that names a stored block shows a child that the
	// type hides, as when a block is decoded by the wrong type. A walk follows
	// none of them, save through HiddenRefs.
	Named []*block.BlockRef
	// Scan is what a scan of the bytes says, nil without one. The hashes it shows
	// to be plain digests leave the list a store recorded.
	Scan *refscan.Children
	// Untyped is the type of each child that Refs gives none, such as one only
	// the recorded list names. It is nil when such a child is copied by its list.
	Untyped any
	// ScanOnly is set when no type decoded the block. Its refs then add to the
	// list a store recorded and cannot stand in for one: only a type shows that a
	// block has no other child.
	ScanOnly bool
}

// IdentityEdges returns the refs a store records for the block, each by its
// identity: a stored child list names blocks, and a transform id belongs to
// the ref alone.
func (d Decoded) IdentityEdges() block.Edges {
	walk := make([]*block.BlockRef, 0, len(d.Refs))
	for _, t := range d.Refs {
		if !t.Ref.GetEmpty() {
			walk = append(walk, block.IdentityRef(t.Ref))
		}
	}
	return block.Edges{Walk: walk, Held: block.IdentityRefs(d.Held)}
}
