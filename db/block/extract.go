package block

import (
	"cmp"
	"slices"
)

// ExtractBlockRefs extracts all outgoing BlockRefs from a block by
// walking BlockWithRefs and recursing into BlockWithSubBlocks.
//
// The traversal captures refs at all nesting levels: direct refs on the block,
// refs inside sub-blocks (e.g., BlockRefSlice), and refs inside
// nested sub-blocks. References and sub-blocks are visited in field-ID order,
// preserving sequence order independently of Go map iteration.
//
// A walk shares one result slice and one sub-block stack across its levels,
// and ranges a BlockWithSubBlockRange instead of collecting its map, so a
// block costs the allocations of its own GetBlockRefs and of the result's
// growth, not a map and a sorted key slice per level.
func ExtractBlockRefs(blk any) ([]*BlockRef, error) {
	return extractRefs(blk, false)
}

// ExtractHeldRefs extracts every block a block holds: the refs
// ExtractBlockRefs returns, and at each level whose block is a
// BlockWithHeldRefs, the refs its GetBlockRefs leaves out, such as another
// bucket's root. A write records these as the block's children, so a stored
// block keeps every block it names. A walker follows ExtractBlockRefs.
func ExtractHeldRefs(blk any) ([]*BlockRef, error) {
	return extractRefs(blk, true)
}

// extractRefs walks blk as ExtractBlockRefs describes, preferring
// GetHeldBlockRefs when held is set.
func extractRefs(blk any, held bool) ([]*BlockRef, error) {
	// A missing block contributes no references.
	if blk == nil {
		return nil, nil
	}
	x := &refExtractor{held: held}
	err := x.extract(blk)
	if err != nil {
		return nil, err
	}
	return x.refs, nil
}

// idSubBlock is a sub-block with its field ID.
type idSubBlock struct {
	// id is the sub-block's field ID.
	id uint32
	// sub is the sub-block.
	sub SubBlock
}

// refExtractor is the state of one ExtractBlockRefs walk.
type refExtractor struct {
	// refs are the references found so far, in walk order.
	refs []*BlockRef
	// subs is a stack of the sub-blocks of the blocks being walked. Each
	// level pushes its own above those of the levels below it, walks them,
	// and truncates the stack back.
	subs []idSubBlock
	// push pushes a ranged sub-block onto subs. It is built once per walk,
	// since a method value passed through an interface allocates.
	push func(id uint32, sub SubBlock)
	// held prefers GetHeldBlockRefs to GetBlockRefs, as ExtractHeldRefs
	// describes.
	held bool
}

// blockRefs returns the direct references of blk by field ID, and nil for a
// block without any.
func (x *refExtractor) blockRefs(blk any) (map[uint32]*BlockRef, error) {
	// A held walk takes the refs a walker leaves out where the block has them.
	if x.held {
		if h, ok := blk.(BlockWithHeldRefs); ok {
			return h.GetHeldBlockRefs()
		}
	}

	// Otherwise take the refs a walker follows.
	if bwr, ok := blk.(BlockWithRefs); ok {
		return bwr.GetBlockRefs()
	}
	return nil, nil
}

// extract appends the references of blk and of its sub-blocks to x.refs.
func (x *refExtractor) extract(blk any) error {
	// Direct references retain their declared field order.
	m, err := x.blockRefs(blk)
	if err != nil {
		return err
	}
	if len(m) != 0 {
		var idBuf [8]uint32
		ids := idBuf[:0]
		for id, ref := range m {
			if ref != nil && !ref.GetEmpty() {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			x.refs = append(x.refs, m[id])
		}
	}

	// Push the inline sub-blocks, ranging them when the block can.
	start := len(x.subs)
	switch b := blk.(type) {
	case BlockWithSubBlockRange:
		if x.push == nil {
			x.push = func(id uint32, sub SubBlock) {
				x.subs = append(x.subs, idSubBlock{id: id, sub: sub})
			}
		}
		b.RangeSubBlocks(x.push)
	case BlockWithSubBlocks:
		for id, sub := range b.GetSubBlocks() {
			x.subs = append(x.subs, idSubBlock{id: id, sub: sub})
		}
	}

	// Walk them in field order. A deeper level pushes above end and
	// truncates back to it, so each entry is read again by index.
	end := len(x.subs)
	slices.SortFunc(x.subs[start:end], func(a, b idSubBlock) int {
		return cmp.Compare(a.id, b.id)
	})
	for i := start; i != end; i++ {
		sub := x.subs[i].sub
		if sub == nil || sub.IsNil() {
			continue
		}
		if err := x.extract(sub); err != nil {
			return err
		}
	}
	x.subs = x.subs[:start]
	return nil
}
