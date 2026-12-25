package sbset

import (
	"errors"
	"fmt"

	"github.com/s4wave/spacewave/db/block"
)

// SubBlockSet is an ordered set of sub-blocks over a block's repeated field.
type SubBlockSet struct {
	alias block.AliasIdentityToken
	// sl holds the elements.
	sl elements
	// bcs is located at the set, or nil.
	bcs *block.Cursor
}

// NewSubBlockSet constructs a set over the field v, or returns nil when v is
// nil. bcs is located at the set's sub-block, or nil when the set is only read.
func NewSubBlockSet[T block.SubBlock](v *[]T, bcs *block.Cursor) *SubBlockSet {
	if v == nil {
		return nil
	}
	return &SubBlockSet{sl: slice[T]{v: v}, bcs: bcs}
}

// DetachRange detaches traversed references for indices in [first, end),
// from last to first. It leaves the container entries unchanged.
func (r *SubBlockSet) DetachRange(first, end int) {
	for i := end - 1; i >= first; i-- {
		r.bcs.ClearRef(uint32(i)) //nolint:gosec // sub-block indices are cursor reference IDs.
	}
}

// DetachAll detaches every traversed reference, leaving container entries unchanged.
func (r *SubBlockSet) DetachAll() {
	r.bcs.ClearAllRefs()
}

// IsNil returns if the object is nil.
func (r *SubBlockSet) IsNil() bool {
	return r == nil
}

// BlockAliasIdentity returns the in-memory alias token for SubBlockSet.
func (r *SubBlockSet) BlockAliasIdentity() *block.AliasIdentityToken {
	return &r.alias
}

// Get gets the sub-block at the index and its cursor.
//
// returns nil if out of bounds.
func (r *SubBlockSet) Get(idx int) (block.SubBlock, *block.Cursor) {
	if idx >= r.Len() {
		return nil, nil
	}
	return r.sl.get(idx), r.follow(idx)
}

// follow returns the cursor of the element at idx, or nil without a set cursor.
func (r *SubBlockSet) follow(idx int) *block.Cursor {
	return r.bcs.FollowSubBlock(uint32(idx)) //nolint:gosec // an index into a list in memory
}

// GetSubBlock gets the sub-block at the index without following its cursor.
//
// returns nil if out of bounds.
func (r *SubBlockSet) GetSubBlock(idx int) block.SubBlock {
	return r.sl.get(idx)
}

// GetCursor returns the cursor located at the set, if set.
func (r *SubBlockSet) GetCursor() *block.Cursor {
	return r.bcs
}

// Len is the number of elements in the collection.
func (r *SubBlockSet) Len() int {
	return r.sl.length()
}

// Move takes the element at from out and inserts it at to, shifting those
// between. Cursors to the elements follow them. It panics if either index is
// out of bounds.
func (r *SubBlockSet) Move(from, to int) {
	r.checkIndex(from)
	r.checkIndex(to)
	r.bcs.MoveRef(uint32(from), uint32(to)) //nolint:gosec // indexes into a list in memory
	r.sl.move(from, to)
}

// Remove drops the element at idx, shifting later elements down. Cursors to
// the other elements follow them, and one to the removed element is detached.
// It panics if idx is out of bounds.
func (r *SubBlockSet) Remove(idx int) {
	// Detach the element's cursor and shift the later ones down over it.
	r.checkIndex(idx)
	r.bcs.ClearRef(uint32(idx))                   //nolint:gosec // an index into a list in memory
	r.bcs.MoveRef(uint32(idx), uint32(r.Len()-1)) //nolint:gosec // indexes into a list in memory

	// Drop the element from the list.
	r.sl.remove(idx)
	r.bcs.MarkDirty()
}

// checkIndex panics unless idx is the index of an element. Move and Remove call
// it before they convert an index to a cursor reference ID, where a negative
// one would wrap around to a huge ID.
func (r *SubBlockSet) checkIndex(idx int) {
	if n := r.Len(); idx < 0 || idx >= n {
		panic(fmt.Sprintf("sbset: index %d out of range with length %d", idx, n))
	}
}

// ApplySubBlock applies a sub-block change with a field id.
func (r *SubBlockSet) ApplySubBlock(id uint32, next block.SubBlock) error {
	if int(id) >= r.Len() {
		return errors.New("sub-block reference out of range")
	}
	if !r.sl.set(int(id), next) {
		return block.ErrUnexpectedType
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (r *SubBlockSet) GetSubBlocks() map[uint32]block.SubBlock {
	return block.CollectSubBlocks(r)
}

// RangeSubBlocks calls fn with each element by its index.
func (r *SubBlockSet) RangeSubBlocks(fn func(id uint32, subBlock block.SubBlock)) {
	for i := range r.Len() {
		fn(uint32(i), r.sl.get(i)) //nolint:gosec
	}
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (r *SubBlockSet) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	// An index out of bounds has no sub-block, even when create is set.
	return func(create bool) block.SubBlock {
		return r.sl.get(int(id))
	}
}

// _ is a type assertion
var (
	_ block.SubBlock               = (*SubBlockSet)(nil)
	_ block.BlockWithSubBlocks     = (*SubBlockSet)(nil)
	_ block.BlockWithSubBlockRange = (*SubBlockSet)(nil)
)
