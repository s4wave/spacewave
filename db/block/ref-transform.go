package block

import (
	"github.com/pkg/errors"
)

// ErrUnknownTransformID is returned when a ref names a transform conf the
// head it is read under does not list.
var ErrUnknownTransformID = errors.New("block ref names an unknown transform conf")

// ErrTransformIDNotStamped is returned when a block decoded under an earlier
// transform conf cannot carry that conf's id on its refs. Such a block would
// lose the encoding of its subtree when its refs move to another block.
var ErrTransformIDNotStamped = errors.New("block cannot carry a transform id on its refs")

// TransformerSet is the Transformer of a head that wrote blocks under earlier
// transform confs. It encodes and decodes with one conf of the head, and
// resolves the id a BlockRef carries to the transformer of the conf the id
// names. Every transformer a set returns is a set over the same confs.
type TransformerSet interface {
	Transformer

	// GetTransformID returns the id of this transformer's conf among the
	// head's confs, or zero when the head gave it none.
	GetTransformID() uint32
	// GetTransformerByID returns the transformer of the conf id names. Zero
	// and this transformer's own id name this transformer. An id the head
	// does not list returns ErrUnknownTransformID.
	GetTransformerByID(id uint32) (Transformer, error)
	// GetTransformIDs returns the id of every conf of the head: this
	// transformer's own first, then the others in ascending order.
	GetTransformIDs() []uint32
}

// HeadTransformers returns the transformer of every conf of the head xfrm
// serves: xfrm first, then one per other conf in ascending id order. A
// transformer that is not a TransformerSet is the only one of its head. A
// reader that holds a block without the ref that named it, such as a proof
// of a stored child list, tries each in turn.
func HeadTransformers(xfrm Transformer) ([]Transformer, error) {
	// A plain transformer serves one conf.
	set, ok := xfrm.(TransformerSet)
	if !ok || set == nil {
		return []Transformer{xfrm}, nil
	}

	// Resolve each conf the head lists.
	ids := set.GetTransformIDs()
	out := make([]Transformer, 0, len(ids))
	for _, id := range ids {
		member, err := set.GetTransformerByID(id)
		if err != nil {
			return nil, err
		}
		out = append(out, member)
	}
	return out, nil
}

// TransformID returns the id of xfrm's conf among its head's confs, or zero
// for a transformer that is not a TransformerSet.
func TransformID(xfrm Transformer) uint32 {
	if set, ok := xfrm.(TransformerSet); ok && set != nil {
		return set.GetTransformID()
	}
	return 0
}

// ResolveRefTransformer returns the transformer of the block ref names, for
// a ref held by a block that xfrm decodes or by a head that xfrm serves. A
// ref without a transform id reads with xfrm. A ref with one reads with the
// conf the id names, and returns ErrUnknownTransformID when xfrm lists no such
// conf, so a marked block is never decoded under another conf.
//
// A walker that decodes blocks itself calls it for each ref with the
// transformer of the block the ref came from, and reads the child's own refs
// with the transformer returned.
func ResolveRefTransformer(xfrm Transformer, ref *BlockRef) (Transformer, error) {
	// An unmarked ref is encoded as the block that holds it.
	id := ref.GetTransformId()
	if id == 0 {
		return xfrm, nil
	}

	// A marked ref needs a transformer that lists the head's confs.
	set, ok := xfrm.(TransformerSet)
	if !ok || set == nil {
		return nil, errors.Wrapf(ErrUnknownTransformID, "id %d", id)
	}
	return set.GetTransformerByID(id)
}

// IdentityRef returns ref without a transform id: ref itself when it carries
// none, and otherwise a ref to the same block that shares ref's hash. A store
// records the blocks a block references by identity, so the refs of a put
// pass through it.
func IdentityRef(ref *BlockRef) *BlockRef {
	if ref.GetTransformId() == 0 {
		return ref
	}
	id := ref.identity()
	return &id
}

// IdentityRefs returns refs with each transform id removed, as IdentityRef
// does. It returns refs itself when none carries an id, and otherwise a new
// slice, so the refs of a decoded block are never changed.
func IdentityRefs(refs []*BlockRef) []*BlockRef {
	// Find the first marked ref. Most lists hold none.
	first := -1
	for i, ref := range refs {
		if ref.GetTransformId() != 0 {
			first = i
			break
		}
	}
	if first < 0 {
		return refs
	}

	// Copy the list with the marked refs replaced by their identities.
	out := make([]*BlockRef, len(refs))
	copy(out, refs[:first])
	for i := first; i < len(refs); i++ {
		out[i] = IdentityRef(refs[i])
	}
	return out
}

// WithTransformID returns a ref to the block ref names, marked with the
// transform id. It returns ref itself when ref already carries id, and nil
// for an empty ref, which names no block to decode.
func WithTransformID(ref *BlockRef, id uint32) *BlockRef {
	// An empty ref names no block, and a ref that carries id is the answer.
	if ref.GetEmpty() {
		return nil
	}
	if ref.GetTransformId() == id {
		return ref
	}

	// Copy the identity so the caller's ref stays as it was.
	out := ref.identity()
	out.TransformId = id
	return &out
}

// BlockWithRefTransformIDs is a block that decides itself which of its refs
// carry a transform id. A block that stores its refs in a form GetBlockRefs
// copies out of, such as a page with its own encoding, implements it because
// a change to a returned ref would not reach the block. A block whose refs
// read under another head's confs, such as an ObjectRef with its own
// transform conf, implements it to keep those refs out of the remap.
type BlockWithRefTransformIDs interface {
	// RemapRefTransformIDs sets the transform id of every non-empty ref the
	// block stores, in itself and in its sub-blocks, whose id is from to the
	// id to. It runs on a block no other reader holds.
	RemapRefTransformIDs(from, to uint32) error
}

// StampDecodedRefs marks the refs of blk, a block just decoded under the
// earlier transform conf id, so each names the conf of the block it
// references wherever the ref moves next. A ref without a transform id is
// encoded as blk is, so it gets id. A ref that already carries an id keeps
// it. The walk covers the sub-blocks of blk.
//
// It runs once per decode, before any other reader holds blk, and reads the
// block's refs twice: O(refs of blk), no store read. It returns
// ErrTransformIDNotStamped for a block type whose refs cannot carry the id,
// rather than leave a ref that would decode under the wrong conf.
func StampDecodedRefs(blk any, id uint32) error {
	// A block of the head's own conf keeps its refs as they are.
	if blk == nil || id == 0 {
		return nil
	}

	// A block that owns its ref transform ids stamps them itself.
	if remap, ok := blk.(BlockWithRefTransformIDs); ok {
		return remap.RemapRefTransformIDs(0, id)
	}

	// Stamp the refs the block returns, then read them again to prove the
	// block stores them by pointer and kept the stamps.
	if withRefs, ok := blk.(BlockWithRefs); ok {
		refs, err := withRefs.GetBlockRefs()
		if err != nil {
			return err
		}
		var stamped bool
		for _, ref := range refs {
			if !ref.GetEmpty() && ref.TransformId == 0 {
				ref.TransformId = id
				stamped = true
			}
		}
		if stamped {
			refs, err = withRefs.GetBlockRefs()
			if err != nil {
				return err
			}
			for _, ref := range refs {
				if !ref.GetEmpty() && ref.TransformId == 0 {
					return errors.Wrapf(ErrTransformIDNotStamped, "%T", blk)
				}
			}
		}
	}

	// Stamp the refs of each sub-block.
	return rangeRefSubBlocks(blk, func(sub SubBlock) error {
		return StampDecodedRefs(sub, id)
	})
}

// ClearCurrentRefTransformID removes the transform id from each ref of blk
// that names id, the conf blk is about to be encoded with: such a ref says
// what an unmarked ref says. The walk covers the sub-blocks of blk. A ref is
// replaced through ApplyBlockRef rather than changed, since a block may share
// a ref with a decoded block other readers hold. O(refs of blk), no store
// read.
func ClearCurrentRefTransformID(blk any, id uint32) error {
	// A head without an id for its conf marks no ref with it.
	if blk == nil || id == 0 {
		return nil
	}

	// A block that owns its ref transform ids clears them itself.
	if remap, ok := blk.(BlockWithRefTransformIDs); ok {
		return remap.RemapRefTransformIDs(id, 0)
	}

	// Replace each ref of the block that names the conf.
	if withRefs, ok := blk.(BlockWithRefs); ok {
		refs, err := withRefs.GetBlockRefs()
		if err != nil {
			return err
		}
		for refID, ref := range refs {
			if ref.GetEmpty() || ref.GetTransformId() != id {
				continue
			}
			if err := withRefs.ApplyBlockRef(refID, IdentityRef(ref)); err != nil {
				return err
			}
		}
	}

	// Clear the refs of each sub-block.
	return rangeRefSubBlocks(blk, func(sub SubBlock) error {
		return ClearCurrentRefTransformID(sub, id)
	})
}

// StripRefTransformIDs removes the transform id from every ref of blk and of
// its sub-blocks, leaving the refs that name its blocks by identity. A
// comparison of two blocks by their encoded bytes strips a copy of each
// first, since a block decoded under an earlier conf carries marks that an
// equal block of the head's conf does not. It changes the refs in place, so
// blk must be a copy no reader holds. O(refs of blk), no store read.
func StripRefTransformIDs(blk any) error {
	// Clear the marks on the refs the block stores by pointer.
	if withRefs, ok := blk.(BlockWithRefs); ok {
		refs, err := withRefs.GetBlockRefs()
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if ref != nil {
				ref.TransformId = 0
			}
		}
	}

	// Clear the marks of each sub-block.
	return rangeRefSubBlocks(blk, func(sub SubBlock) error {
		return StripRefTransformIDs(sub)
	})
}

// rangeRefSubBlocks calls cb with each constructed sub-block of blk and
// returns the first error.
func rangeRefSubBlocks(blk any, cb func(sub SubBlock) error) error {
	// Range the sub-blocks without a map when the block can.
	var err error
	if ranger, ok := blk.(BlockWithSubBlockRange); ok {
		ranger.RangeSubBlocks(func(_ uint32, sub SubBlock) {
			if err == nil && sub != nil && !sub.IsNil() {
				err = cb(sub)
			}
		})
		return err
	}

	// Otherwise walk the map of sub-blocks the block returns.
	withSubs, ok := blk.(BlockWithSubBlocks)
	if !ok {
		return nil
	}
	for _, sub := range withSubs.GetSubBlocks() {
		if sub == nil || sub.IsNil() {
			continue
		}
		if err := cb(sub); err != nil {
			return err
		}
	}
	return nil
}
