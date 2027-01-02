package block

import "context"

// carriedBlock is the decoded form of a block that a writer just encoded. A
// store that keeps the block's bytes in memory keeps the form beside them, so the
// first read of the block neither decrypts nor decodes it. It says nothing of
// where the block is stored: the read that takes it is admitted to the
// decoded-block cache by the store that serves the bytes, as any read is.
type carriedBlock struct {
	// block is the block, which nothing changes anymore.
	block Block
	// blockType and transform identify the decoding that the form stands for, as
	// decodedBlockCacheKey does.
	blockType string
	transform string
}

// carryBlock returns the decoded form to keep beside the bytes encoded from blk
// with xfrm, or nil for a block that its writer or its readers may change.
func carryBlock(blk Block, xfrm Transformer) *carriedBlock {
	// Carry only a block that transactions share without a clone.
	if _, ok := blk.(DecodedBlockShareable); !ok {
		return nil
	}
	typed, ok := blk.(DecodedBlockCacheable)
	if !ok {
		return nil
	}

	// Identify its decoding.
	transform, ok := decodedBlockCacheTransformKey(xfrm)
	if !ok {
		return nil
	}
	return &carriedBlock{block: blk, blockType: typed.DecodedBlockCacheTypeKey(), transform: transform}
}

// markCarriedRead records on ctx the decoded form of ref, which a store serves
// from memory. carried may be nil.
func markCarriedRead(ctx context.Context, ref *BlockRef, carried *carriedBlock) {
	// Ignore a block without a form and a read nobody tracks.
	if carried == nil {
		return
	}
	mark := blockReadMarkFor(ctx, ref)
	if mark == nil {
		return
	}

	// Keep it for the reader.
	mark.mtx.Lock()
	mark.carried = carried
	mark.mtx.Unlock()
}

// carriedFor returns the decoded form the store served with the block when it
// stands for the decoding that key identifies, or nil.
func (m *blockReadMark) carriedFor(key decodedBlockCacheKey) Block {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	if m.carried == nil || m.carried.blockType != key.blockType || m.carried.transform != key.transform {
		return nil
	}
	return m.carried.block
}
