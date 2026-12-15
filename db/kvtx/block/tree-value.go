package kvtx_block

import (
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	iavl "github.com/s4wave/spacewave/db/kvtx/block/iavl"
	okra "github.com/s4wave/spacewave/db/kvtx/block/okra"
	pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
)

// TreeNode is a tree block that holds some of its tree's values by ref. The
// tree's values have no constructor of their own in the node, since the tree
// does not know their type, so a walker that types refs asks the node which
// of its refs are values.
type TreeNode interface {
	// TreeValueRef reports whether the ref with id is one of the tree's
	// values, and whether that value is stored as a Blob.
	TreeValueRef(id uint32) (value, isBlob bool)
}

// TreeValueCtor returns the constructor of the ref with id that the tree
// block blk leaves untyped: a Blob for a value stored as one, values for any
// other value, and nil when blk is no tree node or the ref is no value.
func TreeValueCtor(blk any, id uint32, values block.Ctor) block.Ctor {
	node, ok := blk.(TreeNode)
	if !ok {
		return nil
	}
	value, isBlob := node.TreeValueRef(id)
	switch {
	case !value:
		return nil
	case isBlob:
		return blob.NewBlobBlock
	default:
		return values
	}
}

// TreeOwner is a block that holds kvtx trees in its sub-blocks and declares
// the type of each tree's values. The owner is the one block that knows what
// its trees hold: a tree node records only that a ref is a value, so a walker
// takes the value type from the owner and passes it down the tree.
//
// Invariant: a declared type only changes how a value's bytes are read, never
// which refs a walk follows past a value read correctly. A value decoded under
// its declared type yields every ref the type records (its GetBlockRefs and
// sub-blocks), and a walk keeps following those, so a real block ref inside a
// typed value stays a child and keeps its block from being freed. Fields the
// type holds as data, such as a SHA1 hash, stop reading as refs. Bytes that do
// not decode exactly as the declared type are reported by the walk, never read
// as having no refs.
type TreeOwner interface {
	// GetTreeValueCtor returns the constructor of the values of the tree at
	// sub-block id, or nil when the tree's values are untyped or id holds no
	// tree.
	GetTreeValueCtor(id uint32) block.Ctor
}

// SubTreeValues returns the value constructor the walk passes to sub-block id
// of blk: the one a TreeOwner declares, and otherwise values, so the
// sub-blocks of a tree block keep the tree's value type.
func SubTreeValues(blk any, id uint32, values block.Ctor) block.Ctor {
	if owner, ok := blk.(TreeOwner); ok {
		return owner.GetTreeValueCtor(id)
	}
	return values
}

// Verify the tree nodes implement TreeNode.
var (
	_ TreeNode = (*iavl.Node)(nil)
	_ TreeNode = (*okra.Page)(nil)
	_ TreeNode = (*pagetree.Page)(nil)
)
