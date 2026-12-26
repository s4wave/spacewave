package block

import (
	"context"
	"slices"
)

// sharedBytes holds the decoded bytes of one block in the decoded-block cache,
// for readers that pass a block's bytes on instead of decoding them. It never
// stands for the block itself: it knows none of the block's refs, so it must
// not reach ExtractEdges or a store.
type sharedBytes struct {
	// data is the block after its transform, which nobody may change.
	data []byte
}

// sharedBytesHeapOverhead is the heap one sharedBytes takes besides its data:
// its slice header.
const sharedBytesHeapOverhead = 24

// MarshalVT returns the shared bytes.
func (b *sharedBytes) MarshalVT() ([]byte, error) {
	return b.data, nil
}

// UnmarshalVT takes data as the shared bytes.
func (b *sharedBytes) UnmarshalVT(data []byte) error {
	b.data = data
	return nil
}

// DecodedBlockCacheTypeKey returns the cache identity of a block's bytes.
func (*sharedBytes) DecodedBlockCacheTypeKey() string {
	return "db/block/shared-bytes"
}

// DecodedHeapSize returns the heap bytes the entry retains.
func (b *sharedBytes) DecodedHeapSize() int {
	return sharedBytesHeapOverhead + cap(b.data)
}

// SharesDecodedBlock marks the bytes as shared by every reader.
func (*sharedBytes) SharesDecodedBlock() {}

// FetchShared is FetchWithKeep through the decoded-block cache, so a repeated
// read of a block costs no store read and no decode. The returned bytes are
// shared with other readers: the caller must not change them.
//
// The cache holds only bytes a durable store served, as Unmarshal does. A block
// whose store asks to keep it is not cached here, so every reader until one
// decodes it still receives keep.
func (c *Cursor) FetchShared(ctx context.Context) (data []byte, keep func(context.Context, Edges), found bool, err error) {
	// A nil cursor reads nothing.
	if c == nil {
		return nil, nil, false, nil
	}

	// Answer from the cache when it holds the block's bytes.
	ctx = c.decodedBlockCacheContext(ctx)
	xfrm, err := c.refTransformer(c.pos.ref)
	if err != nil {
		return nil, nil, false, err
	}
	entry := &sharedBytes{}
	key, token, cached, err := c.lookupDecoded(ctx, entry, xfrm, true)
	if err != nil {
		return nil, nil, false, err
	}
	if held, ok := cached.(*sharedBytes); ok {
		return held.data, nil, true, nil
	}

	// Read the block under a mark that records who served it.
	fetchCtx, mark := withBlockReadMark(ctx, c.pos.ref)
	data, stored, found, err := c.fetchAt(fetchCtx, c.pos.ref)
	if err != nil || !found {
		return nil, nil, found, err
	}
	if keep := mark.takeKeep(); keep != nil {
		return data, keep, true, nil
	}

	// Share the bytes without spare capacity, so an append copies them.
	entry.data = slices.Clip(data)
	if key != (decodedBlockCacheKey{}) {
		if err := storeDecodedBlock(ctx, key, token, entry, stored, true, mark); err != nil {
			return nil, nil, false, err
		}
	}
	return entry.data, nil, true, nil
}

// _ is a type assertion
var (
	_ Block                 = (*sharedBytes)(nil)
	_ DecodedBlockCacheable = (*sharedBytes)(nil)
	_ DecodedBlockHeapSizer = (*sharedBytes)(nil)
	_ DecodedBlockShareable = (*sharedBytes)(nil)
)
