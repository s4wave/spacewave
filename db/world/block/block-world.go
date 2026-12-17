package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	block_kvtx "github.com/s4wave/spacewave/db/kvtx/block"
)

// NewWorld constructs a new empty world.
//
// The world starts with an empty changelog head so the root always encodes to
// at least one byte: an all-zero World stores as an empty reference, which
// reads as no World at all.
//
// A node graph World starts with the roots of both trees, which carry the
// format's tags, so a build that does not know the format refuses the World
// from its first commit on.
func NewWorld(format WorldFormat, disableChangelog bool) *World {
	w := &World{LastChange: &ChangeLogLL{}, LastChangeDisable: disableChangelog, Format: format}
	if format == WorldFormat_WORLD_FORMAT_NODE_GRAPH {
		w.ObjectKeyValue = format.newObjectTree()
		w.GraphKeyValue = block_kvtx.NewKeyValueStore(format.graphImpl())
	}
	return w
}

// NewWorldBlock constructs a new world state block.
func NewWorldBlock() block.Block {
	return &World{}
}

// DecodedBlockCacheTypeKey returns the decoded-block cache type key.
func (w *World) DecodedBlockCacheTypeKey() string {
	return "db/world/block.World"
}

// SharesDecodedBlockWithReaders marks World as safe for read-only transactions
// to share without cloning; write transactions still take a private copy.
func (w *World) SharesDecodedBlockWithReaders() {}

// BlockKind tags each stored World block for the page walk.
func (w *World) BlockKind() block.BlockKind {
	return kindWorld
}

// UnmarshalWorld unmarshals a world block from a cursor.
// Returns nil, nil if the cursor is empty.
func UnmarshalWorld(ctx context.Context, bcs *block.Cursor) (*World, error) {
	return block.UnmarshalBlock[World](ctx, bcs)
}

// ApplyBlockRef applies a ref change with a field id.
// The reference may be nil if the child block is nil.
func (w *World) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	if id == 7 {
		w.PrevChanges = ptr
	}
	return nil
}

// GetBlockRefs returns all block references by ID.
// Values may be nil. Pending references in a cursor are not included.
func (w *World) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	return map[uint32]*block.BlockRef{7: w.GetPrevChanges()}, nil
}

// GetBlockRefCtor returns the constructor for the block at the ref id.
// Return nil to indicate invalid ref ID or unknown.
func (w *World) GetBlockRefCtor(id uint32) block.Ctor {
	if id == 7 {
		return NewChangeLogLLBlock
	}
	return nil
}

// ApplySubBlock applies a sub-block change with a field id.
func (w *World) ApplySubBlock(id uint32, next block.SubBlock) error {
	switch id {
	case 1:
		v, ok := next.(*block_kvtx.KeyValueStore)
		if !ok {
			return block.ErrUnexpectedType
		}
		w.ObjectKeyValue = v
	case 2:
		v, ok := next.(*block_kvtx.KeyValueStore)
		if !ok {
			return block.ErrUnexpectedType
		}
		w.GraphKeyValue = v
	case 3:
		v, ok := next.(*ChangeLogLL)
		if !ok {
			return block.ErrUnexpectedType
		}
		w.LastChange = v
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (w *World) GetSubBlocks() map[uint32]block.SubBlock {
	// Return the object, graph, and last-change sub-blocks.
	m := make(map[uint32]block.SubBlock)
	m[1] = w.GetObjectKeyValue()
	m[2] = w.GetGraphKeyValue()
	m[3] = w.GetLastChange()
	return m
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (w *World) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	switch id {
	case 1:
		return worldTreeSubBlockCtor(&w.ObjectKeyValue, w.GetFormat().newObjectTree)
	case 2:
		return worldTreeSubBlockCtor(&w.GraphKeyValue, func() *block_kvtx.KeyValueStore {
			return block_kvtx.NewKeyValueStore(w.GetFormat().graphImpl())
		})
	case 3:
		return NewChangeLogLLSubBlockCtor(&w.LastChange)
	default:
		return nil
	}
}

func worldTreeSubBlockCtor(r **block_kvtx.KeyValueStore, ctor func() *block_kvtx.KeyValueStore) block.SubBlockCtor {
	return func(create bool) block.SubBlock {
		v := *r
		if v == nil {
			if !create {
				return nil
			}
			v = ctor()
			*r = v
		}
		return v
	}
}

// GetTreeValueCtor returns the type of the values of the tree at sub-block
// id: the object tree holds Objects, and the graph tree holds no typed values.
func (w *World) GetTreeValueCtor(id uint32) block.Ctor {
	if id == 1 {
		return NewObjectBlock
	}
	return nil
}

// _ is a type assertion
var (
	_ block_kvtx.TreeOwner            = (*World)(nil)
	_ block.Block                     = (*World)(nil)
	_ block.DecodedBlockCacheable     = (*World)(nil)
	_ block.DecodedBlockReadShareable = (*World)(nil)
	_ block.BlockWithKind             = (*World)(nil)
	_ block.BlockWithRefs             = (*World)(nil)
	_ block.BlockWithSubBlocks        = (*World)(nil)
)
