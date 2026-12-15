package kvtx_block_pagetree

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// rootPageRefID is the reference id of the Root's top page.
const rootPageRefID = 1

// MaxHeight is the greatest height of a tree. A level holds at most half as
// many pages as the level below it, so no tree comes near it.
const MaxHeight = 64

// NewRootBlock constructs a new page tree root block.
func NewRootBlock() block.Block {
	return &Root{}
}

// NewRootSubBlockCtor returns the sub-block constructor.
func NewRootSubBlockCtor(r **Root) block.SubBlockCtor {
	return block.NewSubBlockCtor(r, func() *Root { return &Root{} })
}

// IsNil checks if the object is nil.
func (r *Root) IsNil() bool {
	return r == nil
}

// BlockAliasIdentity returns the in-memory alias token for Root.
func (r *Root) BlockAliasIdentity() *block.AliasIdentityToken {
	return &r.unknownFields
}

// Validate checks that the root's page reference, size and height agree: an
// empty tree has none of them, and any other tree has all three.
func (r *Root) Validate() error {
	if r.GetSize() == 0 {
		if r.GetHeight() != 0 || !r.GetPageRef().GetEmpty() {
			return errors.Wrap(ErrMalformedRoot, "empty tree with a page")
		}
		return nil
	}
	if r.GetHeight() == 0 || r.GetHeight() > MaxHeight {
		return errors.Wrap(ErrMalformedRoot, "height")
	}
	return r.GetPageRef().Validate(false)
}

// ApplyBlockRef applies a ref change with a field id.
func (r *Root) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	if id == rootPageRefID {
		r.PageRef = ptr
	}
	return nil
}

// GetBlockRefs returns all block references by ID.
func (r *Root) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	if r.GetPageRef().GetEmpty() {
		return nil, nil
	}
	return map[uint32]*block.BlockRef{rootPageRefID: r.GetPageRef()}, nil
}

// GetBlockRefCtor returns the constructor for the block at the ref id.
func (r *Root) GetBlockRefCtor(id uint32) block.Ctor {
	if id == rootPageRefID {
		return NewPageBlock
	}
	return nil
}

// _ is a type assertion
var (
	_ block.Block         = (*Root)(nil)
	_ block.SubBlock      = (*Root)(nil)
	_ block.BlockWithRefs = (*Root)(nil)
)
