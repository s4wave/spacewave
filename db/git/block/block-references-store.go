package git_block

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	block_kvtx "github.com/s4wave/spacewave/db/kvtx/block"
)

// NewReferencesStoreBlock builds a new repo references block.
func NewReferencesStoreBlock() block.Block {
	return &ReferencesStore{}
}

// IsNil returns if the object is nil.
func (r *ReferencesStore) IsNil() bool {
	return r == nil
}

// Validate validates the object cursorily.
func (r *ReferencesStore) Validate() error {
	if err := r.GetKvtxRoot().Validate(); err != nil {
		return errors.Wrap(err, "kvtx_root")
	}
	return nil
}

// BuildRefTree builds the iavl tree.
//
// Bcs should be located at r.
func (r *ReferencesStore) BuildRefTree(ctx context.Context, bcs *block.Cursor) (kvtx.BlockTx, error) {
	return block_kvtx.BuildKvTransaction(ctx, bcs.FollowSubBlock(1), true)
}

// ApplySubBlock applies a sub-block change with a field id.
func (r *ReferencesStore) ApplySubBlock(id uint32, next block.SubBlock) error {
	switch id {
	case 1:
		v, ok := next.(*block_kvtx.KeyValueStore)
		if !ok {
			return block.ErrUnexpectedType
		}
		r.KvtxRoot = v
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (r *ReferencesStore) GetSubBlocks() map[uint32]block.SubBlock {
	if r == nil {
		return nil
	}

	v := make(map[uint32]block.SubBlock)
	v[1] = r.GetKvtxRoot()
	return v
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (r *ReferencesStore) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	if r == nil {
		return nil
	}
	switch id {
	case 1:
		return block_kvtx.NewKeyValueStoreSubBlockCtor(&r.KvtxRoot)
	}
	return nil
}

// GetTreeValueCtor returns the type of the values of the tree at sub-block
// id: the reference tree holds References.
func (r *ReferencesStore) GetTreeValueCtor(id uint32) block.Ctor {
	if id == 1 {
		return NewReferenceBlock
	}
	return nil
}

// _ is a type assertion
var (
	_ block_kvtx.TreeOwner     = (*ReferencesStore)(nil)
	_ block.Block              = (*ReferencesStore)(nil)
	_ block.BlockWithSubBlocks = (*ReferencesStore)(nil)
)
