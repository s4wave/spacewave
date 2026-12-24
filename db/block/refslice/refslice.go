package refslice

import (
	"errors"
	"sort"

	"github.com/s4wave/spacewave/db/block"
)

// ErrOutOfBounds indicates a ref was out of bounds.
var ErrOutOfBounds = errors.New("ref out of bounds")

// BlockRefSlice implements block ref slice functions.
type BlockRefSlice struct {
	alias block.AliasIdentityToken
	refs  *[]*block.BlockRef
	// bcs is a sub-block cursor located at the slice.
	bcs *block.Cursor
	// blockCtor can be nil, should construct a block at index.
	blockCtor func(idx int) block.Ctor
}

// BlockCtor should construct a block at an index.
type BlockCtor func()

// NewBlockRefSlice builds a new BlockRefSlice from a slice pointer.
// bcs can be nil, should be a cursor located at the slice.
// blockCtor can be nil, should construct a block at index.
// on a object containing []*block.BlockRef, use FollowSubBlock(refID).
func NewBlockRefSlice(
	refs *[]*block.BlockRef,
	bcs *block.Cursor,
	blockCtor func(idx int) block.Ctor,
) *BlockRefSlice {
	return &BlockRefSlice{refs: refs, bcs: bcs, blockCtor: blockCtor}
}

// NewBlockRefSliceSubBlockCtor returns the sub-block constructor.
func NewBlockRefSliceSubBlockCtor(
	refs *[]*block.BlockRef,
	bcs *block.Cursor,
	blockCtor func(idx int) block.Ctor,
) block.SubBlockCtor {
	if refs == nil {
		return nil
	}
	return func(create bool) block.SubBlock {
		return NewBlockRefSlice(refs, bcs, blockCtor)
	}
}

// IsNil checks if the object is nil.
func (d *BlockRefSlice) IsNil() bool {
	return d == nil
}

// BlockAliasIdentity returns the in-memory alias token for BlockRefSlice.
func (d *BlockRefSlice) BlockAliasIdentity() *block.AliasIdentityToken {
	return &d.alias
}

// GetRefs returns the refs slice.
func (d *BlockRefSlice) GetRefs() []*block.BlockRef {
	if d == nil || d.refs == nil {
		return nil
	}
	return *d.refs
}

// Len is the number of elements in the collection.
func (d *BlockRefSlice) Len() int {
	if d.refs == nil {
		return 0
	}
	return len(*d.refs)
}

// Less reports whether the element with
// index i should sort before the element with index j.
// does not do bounds checks.
func (d *BlockRefSlice) Less(i, j int) bool {
	if d.refs == nil {
		return false
	}
	refs := *d.refs
	return refs[i].LessThan(refs[j])
}

// Swap swaps the elements with indexes i and j.
// If bcs is set on ref slice, also swaps reference ids.
func (d *BlockRefSlice) Swap(i, j int) {
	// Require a reference slice before swapping its entries.
	if d.refs == nil {
		return
	}
	refs := *d.refs

	// Keep the block cursor references aligned with the swapped entries.
	if d.bcs != nil {
		iref := d.bcs.FollowRef(uint32(i), refs[i]) //nolint:gosec
		jref := d.bcs.FollowRef(uint32(j), refs[j]) //nolint:gosec
		// swap
		d.bcs.SetRef(uint32(i), jref) //nolint:gosec
		d.bcs.SetRef(uint32(j), iref) //nolint:gosec
	}

	// swap slice positions
	p := refs[i]
	refs[i] = refs[j]
	refs[j] = p
}

// BlockPreWriteHook is called when writing the block.
func (d *BlockRefSlice) BlockPreWriteHook() error {
	d.SortBlockRefs()
	return nil
}

// SortBlockRefs sorts a ref slice.
func (d *BlockRefSlice) SortBlockRefs() {
	sort.Sort(d)
}

// ApplyBlockRef applies a ref change with a field id.
// The reference may be nil if the child block is nil.
func (d *BlockRefSlice) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	// Extend the reference slice as needed and apply the reference at its field ID.
	if d.refs == nil {
		return errors.New("nil refs slice reference")
	}
	refSlice := *d.refs
	oldLen := len(refSlice)
	if int(id) >= len(refSlice) {
		if int(id) < cap(refSlice) {
			// extend slice and nil the old positions
			refSlice = refSlice[:int(id)+1]
			for ix := oldLen; ix < len(refSlice); ix++ {
				refSlice[ix] = nil
			}
		} else {
			ds := make([]*block.BlockRef, id+1)
			copy(ds, refSlice)
			refSlice = ds
		}
	}
	refSlice[id] = ptr
	*d.refs = refSlice
	return nil
}

// GetBlockRefs returns all block references by ID.
// May return nil, and values may also be nil.
// Note: GetBlockRefs does not include pending references (in a cursor).
func (d *BlockRefSlice) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	// Return no block references for an empty slice.
	refSlice := *d.refs
	if len(refSlice) == 0 {
		return nil, nil
	}

	// Collect the nonnil slice references by their block field IDs.
	m := make(map[uint32]*block.BlockRef)
	for i, r := range refSlice {
		if r != nil {
			m[uint32(i)] = r //nolint:gosec
		}
	}
	if len(m) == 0 {
		m = nil
	}
	return m, nil
}

// GetBlockRefCtor returns the constructor for the block at the ref id.
// Return nil to indicate invalid ref ID or unknown.
func (d *BlockRefSlice) GetBlockRefCtor(id uint32) block.Ctor {
	if d.blockCtor == nil {
		return nil
	}
	return d.blockCtor(int(id))
}

// _ is a type assertion
var (
	_ sort.Interface              = (*BlockRefSlice)(nil)
	_ block.SubBlock              = (*BlockRefSlice)(nil)
	_ block.BlockWithRefs         = (*BlockRefSlice)(nil)
	_ block.BlockWithPreWriteHook = (*BlockRefSlice)(nil)
)
