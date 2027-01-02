package block

import (
	"context"

	"github.com/s4wave/spacewave/net/hash"
)

// BlockWithSharedEncoding is a block whose encoding never changes once the block
// is built, such as a page that keeps its encoded bytes. A write keeps those
// bytes instead of copying them.
type BlockWithSharedEncoding interface {
	Block

	// SharedEncoding returns the bytes MarshalVT returns a copy of. Neither the
	// block nor the caller changes them afterwards. GetBlockRefs of the block
	// returns references that the caller owns.
	SharedEncoding() ([]byte, error)
}

// encodedBlock is a block encoded for storage, with its content already hashed.
type encodedBlock struct {
	// data is the stored form, or empty for an empty block.
	data []byte
	// opts are the put options of this write alone. ForceBlockRef is the hash
	// of data, and Refs and HeldRefs are the edges of the block.
	opts *PutOpts
	// kind is the kind of the block.
	kind BlockKind
	// owned reports that nothing else changes data or the references in opts,
	// so a store may keep them without a copy.
	owned bool
	// carried is the decoded form to keep beside data, or nil.
	carried *carriedBlock
}

// encodeBlock encodes and hashes blk as the transaction stores it. An empty
// block has no data and no options. The transaction's own writer holds blk.
func (t *Transaction) encodeBlock(blk any) (*encodedBlock, error) {
	// Require a block that has an encoding of its own.
	bk, err := CastToBlock(blk)
	if err != nil {
		return nil, err
	}

	// A ref naming the conf this block is encoded with says what an unmarked
	// ref says, so it is stored unmarked.
	if id := TransformID(t.xfrm); id != 0 {
		if err := ClearCurrentRefTransformID(blk, id); err != nil {
			return nil, err
		}
	}

	// Take the block's own bytes when they never change and no transformer
	// modifies them in place. Cap capacity so an append cannot touch backing
	// bytes past the slice length.
	shared, owned := bk.(BlockWithSharedEncoding)
	var data []byte
	if owned && (t.xfrm == nil || readOnlyEncodeTransformer(t.xfrm)) {
		data, err = shared.SharedEncoding()
		if err == nil && t.xfrm != nil {
			data = data[:len(data):len(data)]
		}
	} else {
		data, err = bk.MarshalVT()
	}
	if err != nil || len(data) == 0 {
		return &encodedBlock{}, err
	}
	if t.xfrm != nil {
		if data, err = t.xfrm.EncodeBlock(data); err != nil {
			return nil, err
		}
	}

	// Hash the stored form with the transaction's resolved hash type.
	hashType := t.putOpts.GetHashType()
	sum, err := hash.Sum(hashType, data)
	if err != nil {
		return nil, err
	}

	// Record the walk and held-only refs in options of this write's own.
	edges, err := ExtractEdges(blk)
	if err != nil {
		return nil, err
	}
	opts := clonePutOpts(t.putOpts)
	opts.HashType = hashType
	opts.ForceBlockRef = NewBlockRef(sum)
	opts.Refs, opts.HeldRefs, opts.RefsKnown = IdentityRefs(edges.Walk), IdentityRefs(edges.Held), true
	return &encodedBlock{data: data, opts: opts, kind: KindOf(blk), owned: owned}, nil
}

// StageBlock encodes blk and puts it in the transaction's staging store, which
// it creates over inner on first use, and returns the block's reference, or nil
// for an empty block. It writes what a transaction of the block alone would,
// without a cursor graph: one encode, one hash and no store read. blk is a
// finished block with no unwritten child, and the caller gives up its use.
func (t *Transaction) StageBlock(ctx context.Context, inner StoreOps, blk Block) (*BlockRef, error) {
	// Run the block's hook before it is encoded.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if hooked, ok := blk.(BlockWithPreWriteHook); ok {
		if err := hooked.BlockPreWriteHook(); err != nil {
			return nil, err
		}
	}

	// Encode the block and stage it.
	enc, err := t.encodeBlock(blk)
	if err != nil || len(enc.data) == 0 {
		return nil, err
	}
	enc.carried = carryBlock(blk, t.xfrm)
	if err := t.StageWrites(ctx, inner).putEncoded(ctx, enc); err != nil {
		return nil, err
	}
	return enc.opts.GetForceBlockRef(), nil
}

// readOnlyEncodeTransformer reports whether xfrm promises not to modify its
// EncodeBlock input slice.
func readOnlyEncodeTransformer(xfrm Transformer) bool {
	ro, ok := xfrm.(ReadOnlyEncodeTransformer)
	return ok && ro.ReadOnlyEncodeBlock()
}
