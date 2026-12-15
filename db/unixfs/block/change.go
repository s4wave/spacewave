package unixfs_block

import "github.com/s4wave/spacewave/db/block"

// IsNil returns if the object is nil.
func (c *FSChange) IsNil() bool {
	return c == nil
}

// fsChangeValueRefShift separates the value_ref field number from the entry
// index in an FSChange ref id.
const fsChangeValueRefShift = 24

// ApplyBlockRef applies a ref change with a field id. Entry i of value_ref
// uses the id 8<<fsChangeValueRefShift | i.
func (c *FSChange) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	// Apply a single ref field by its proto field number.
	switch id {
	case 2:
		c.PrevRef = ptr.Clone()
		return nil
	case 4:
		c.TransactionRef = ptr.Clone()
		return nil
	}

	// Apply one entry of the repeated value_ref field.
	if id>>fsChangeValueRefShift != 8 {
		return nil
	}
	idx := int(id & (1<<fsChangeValueRefShift - 1))
	if idx < len(c.GetValueRef()) {
		c.ValueRef[idx] = ptr.Clone()
	}
	return nil
}

// GetBlockRefs returns the previous change as field 2, the transaction as
// field 4, and entry i of value_ref as 8<<fsChangeValueRefShift | i. The
// FSObject that carries this change as a sub-block holds each of them.
func (c *FSChange) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	// List the single ref fields by their proto field numbers.
	refs := make(map[uint32]*block.BlockRef, 2+len(c.GetValueRef()))
	refs[2] = c.GetPrevRef()
	refs[4] = c.GetTransactionRef()

	// List each value_ref entry under its indexed id.
	for i, ref := range c.GetValueRef() {
		refs[8<<fsChangeValueRefShift|uint32(i)] = ref //nolint:gosec
	}
	return refs, nil
}

// GetBlockRefCtor returns nil: the change, transaction and value blocks are
// opaque to this package.
func (c *FSChange) GetBlockRefCtor(id uint32) block.Ctor {
	return nil
}

// _ is a type assertion
var (
	_ block.SubBlock      = (*FSChange)(nil)
	_ block.BlockWithRefs = (*FSChange)(nil)
)
