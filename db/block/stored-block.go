package block

import "context"

// StoredBlock is a block's stored bytes with its outgoing refs.
type StoredBlock struct {
	// Data is the stored block data.
	Data []byte
	// Refs are the block's outgoing refs when RefsSource records them.
	Refs []*BlockRef
	// HeldRefs are the block's held-only refs, such as cross-bucket roots,
	// when the read knows them: a PendingStore or BufferedStore serving a kept
	// block sets them from the put. They keep their targets live and are not
	// edges of this store's graph, so a walker follows Refs only, as
	// BlockWithHeldRefs describes. A read that records no held refs leaves
	// them nil.
	HeldRefs []*BlockRef
	// RefsSource says what the read knows of Refs. Only RefsAsserted refs may
	// set the RefsKnown of a put into a store that marks lists from them, as
	// RefsSource describes.
	RefsSource RefsSource
	// Linked is set by the linked files' copy tier (see the filesegment
	// Store's GetCopyTier), which a copy chain reads after every Volume tier,
	// so a file on this Device is the block's only copy here, and a changed
	// file reads as missing. A DEX Store sets it, with no Data, for a linked
	// answer: a linked file is the block's only copy on the answering
	// Device (see dex_solicit.WithLinkedAnswers). The read path never sets
	// it, and a read-through fill never writes a Linked block.
	Linked bool
	// Peer is set by a read that a peer served. A store layered below this
	// Device's cache may lack the block, so a cache that keeps it must queue
	// it for upload.
	Peer bool
}

// GetBlockWithoutRefs implements GetStoredBlock for a store that keeps block
// bytes without their refs. Returns nil when the block is not found.
func GetBlockWithoutRefs(ctx context.Context, store StoreOps, ref *BlockRef) (*StoredBlock, error) {
	data, found, err := store.GetBlock(ctx, ref)
	if err != nil || !found {
		return nil, err
	}
	return &StoredBlock{Data: data}, nil
}

// ReadStoredBlock reads a block from store, with its refs when withRefs is
// set. Returns nil when the block is not found.
func ReadStoredBlock(ctx context.Context, store StoreOps, ref *BlockRef, withRefs bool) (*StoredBlock, error) {
	if withRefs {
		return store.GetStoredBlock(ctx, ref)
	}
	return GetBlockWithoutRefs(ctx, store, ref)
}

// GetData returns the block data, or nil for a nil block.
func (b *StoredBlock) GetData() []byte {
	if b == nil {
		return nil
	}
	return b.Data
}

// GetRefs returns the block's outgoing refs, or nil for a nil block.
func (b *StoredBlock) GetRefs() []*BlockRef {
	if b == nil {
		return nil
	}
	return b.Refs
}

// GetHeldRefs returns the block's held-only refs, or nil for a nil block.
func (b *StoredBlock) GetHeldRefs() []*BlockRef {
	if b == nil {
		return nil
	}
	return b.HeldRefs
}

// GetRefsSource returns what the read knows of the refs, RefsUnknown for a
// nil block.
func (b *StoredBlock) GetRefsSource() RefsSource {
	if b == nil {
		return RefsUnknown
	}
	return b.RefsSource
}

// PutOpts returns options that store the block under ref with its refs,
// declaring them known only when they are asserted. Listed refs go with the
// put as partial refs, which a store that marks lists treats as no list. The
// held refs go with the put as the block's held-only refs.
func (b *StoredBlock) PutOpts(ref *BlockRef) *PutOpts {
	return b.PutBatchEntry(ref).PutOpts()
}

// PutBatchEntry returns the batch entry that stores the block under ref with
// its refs, as PutOpts does. The entry shares the block's bytes and refs.
func (b *StoredBlock) PutBatchEntry(ref *BlockRef) *PutBatchEntry {
	return &PutBatchEntry{Ref: ref, Data: b.Data, Refs: b.Refs, HeldRefs: b.HeldRefs, RefsKnown: b.RefsSource.Asserted()}
}
