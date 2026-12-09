package block_mock

import (
	"errors"

	"github.com/s4wave/spacewave/db/block"
)

// NewRootBlock constructs a new root block.
func NewRootBlock() block.Block {
	return &Root{}
}

// IsNil returns if the object is nil.
func (r *Root) IsNil() bool {
	return r == nil
}

// ApplySubBlock applies a sub-block change with a field id.
func (r *Root) ApplySubBlock(id uint32, next block.SubBlock) error {
	var ok bool
	switch id {
	case 1:
		r.ExampleSubBlock, ok = next.(*SubBlock)
		if !ok {
			return errors.New("sub-block must be of type SubBlock")
		}
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (r *Root) GetSubBlocks() map[uint32]block.SubBlock {
	if r == nil {
		return nil
	}
	return map[uint32]block.SubBlock{
		1: r.GetExampleSubBlock(),
	}
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (r *Root) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	switch id {
	case 1:
		return func(write bool) block.SubBlock {
			ex := r.ExampleSubBlock
			if write && ex == nil {
				ex = &SubBlock{}
				r.ExampleSubBlock = ex
			}
			return ex
		}
	}
	return nil
}

// _ is a type assertion
var (
	_ block.Block              = (*Root)(nil)
	_ block.BlockWithSubBlocks = (*Root)(nil)
)
