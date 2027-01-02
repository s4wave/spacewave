package block

import (
	"context"
	"errors"
	"runtime/trace"
	"time"
)

// Cursor tracks traversal of a block reference DAG structure with an associated
// Transaction. Manages interacting with block handles, the transaction cache,
// the decoder and marshaller, and the transformers.
type Cursor struct {
	// t is the transaction.
	// if nil: cursor is ephemeral (no associated block graph).
	t *Transaction
	// store is the block store to read from
	// if nil, use the store from transaction.
	store StoreOps
	// pos is the current block handle
	// if ephemeral, does not contain a block graph.
	pos *handle
}

// newCursor builds a new cursor.
func newCursor(t *Transaction, pos *handle, storeOverride StoreOps) *Cursor {
	return &Cursor{t: t, pos: pos, store: storeOverride}
}

// IsSubBlock indicates if the cursor is currently at a sub-block position.
func (c *Cursor) IsSubBlock() bool {
	if c == nil {
		return false
	}

	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}
	return c.pos.isSubBlock
}

// IsDirty indicates if the position or any sub-positions were changed.
func (c *Cursor) IsDirty() bool {
	if c != nil && c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}
	if c == nil || c.pos == nil {
		return false
	}
	return c.pos.dirty
}

// GetTransaction returns the cursor's associated transaction, may be nil.
func (c *Cursor) GetTransaction() *Transaction {
	if c == nil {
		return nil
	}
	return c.t
}

// GetBlockStore returns the block store used for the transaction.
func (c *Cursor) GetBlockStore() (StoreOps, bool) {
	if c != nil {
		if c.store != nil {
			return c.store, true
		}
		if c.t != nil {
			return c.t.store, false
		}
	}
	return nil, false
}

// SetBlockStore sets the store to read from for this cursor and all sub-cursors.
// If nil, will use the default bucket attached to the block transaction.
func (c *Cursor) SetBlockStore(store StoreOps) {
	if c != nil {
		c.store = store
	}
}

// CloneBlock tries to clone the contained block.
//
// returns ErrUnexpectedType or ErrNotClonable if the block was not clonable.
func (c *Cursor) CloneBlock() (any, error) {
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	return CloneBlock(c.pos.blk)
}

// Detach clones the cursor position.
//
// If keepRefs is set, adds the new location as a parent of all previously
// referenced blocks.
//
// Note: does not copy/clone the Block object.
func (c *Cursor) Detach(keepRefs bool) *Cursor {
	// Ignore a missing cursor when detaching its position.
	if c == nil {
		return nil
	}

	// Protect the source position while cloning its graph links.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// clone the cursor
	nc := &Cursor{store: c.store, t: c.t}
	nc.pos = c.pos.Clone()
	nc.pos.blkPreWrite = nil
	nc.pos.isSubBlock = false

	// Register the detached position and retain its child links.
	if c.t != nil {
		// Attach the detached position to each retained child block.
		if keepRefs {
			c.pos.refHandles.forEach(func(_ uint32, ref *refHandle) bool {
				if ref.target == nil || ref.src != c.pos {
					return true
				}

				// Link the retained child to the detached cursor.
				tc := newCursor(nc.t, ref.target, nc.store)
				_ = tc.addParent(nc, ref.id)
				return true
			})
		}
	}

	return nc
}

// DetachTransaction creates a new ephemeral transaction rooted at the cursor.
// The detached cursor reads through the source transaction's staged writes, so
// it can load blocks the source staged but has not yet published.
func (c *Cursor) DetachTransaction() *Cursor {
	// Ignore a missing cursor when detaching its transaction.
	if c == nil {
		return nil
	}

	// Clone the cursor, keeping the source's view of staged blocks.
	store := c.store
	if store == nil && c.t != nil {
		if staged := c.t.GetStagedStore(); staged != nil {
			store = staged
		}
	}
	nc := &Cursor{store: store, t: c.t}
	nc.pos = c.pos.Clone()
	nc.pos.blkPreWrite = nil
	nc.pos.isSubBlock = false
	nc.t = c.t.cloneDetached(nc.pos, true)
	return nc
}

// DetachRecursive clones the cursor position and all referenced positions.
//
// Note: if !cloneBlocks, does not copy/clone the Block objects.
func (c *Cursor) DetachRecursive(detachTx, cloneBlocks, markDirty bool) *Cursor {
	// Ignore a missing cursor when detaching its block graph.
	if c == nil {
		return nil
	}

	// Protect the source graph while cloning its positions.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// Clone the root position and select the detached transaction.
	oldTx := c.t
	nroot := c.pos.Clone()
	nroot.isSubBlock = false
	nc := &Cursor{store: c.store, pos: nroot, t: oldTx}
	if detachTx && c.t != nil {
		// detach the transaction
		nc.t = c.t.cloneDetached(nroot, !cloneBlocks)
	}

	// Copy the referenced positions into the detached graph.
	c.copyToRecursive(nc, cloneBlocks, markDirty)
	return nc
}

// Parents returns new cursors pointing to the parent blocks.
// Note: the parent list is completely dependent on the order the graph was traversed.
// Note: returns nil if the cursor is ephemeral (with Detach call).
func (c *Cursor) Parents() []*Cursor {
	// Ignore cursor positions without a transaction graph.
	if c == nil || c.t == nil || c.pos == nil {
		return nil
	}

	// Protect the parent edges while reading the cursor graph.
	c.t.mtx.Lock()
	defer c.t.mtx.Unlock()

	// Expose each parent position through a cursor.
	out := make([]*Cursor, len(c.pos.parents))
	for i, p := range c.pos.parents {
		out[i] = newCursor(c.t, p.src, c.store)
	}
	return out
}

// GetBlock returns the current loaded block at the position.
// May be nil if Fetch or Unmarshal or SetBlock have not been called.
// Returns isSubBlock.
func (c *Cursor) GetBlock() (any, bool) {
	if c == nil {
		return nil, false
	}

	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}
	return c.pos.blk, c.pos.isSubBlock
}

// SetRefAtCursor sets the reference at the cursor location.
// If ref is not equal to the existing ref, and clearBlock is set, blk is set to nil.
func (c *Cursor) SetRefAtCursor(ref *BlockRef, clearBlock bool) {
	// Ignore a missing cursor when replacing its block reference.
	if c == nil {
		return
	}

	// Protect the cursor position while replacing its reference.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// Preserve the loaded block when its reference is unchanged.
	if ref != nil {
		if c.pos.ref != nil {
			if c.pos.ref.EqualsRef(ref) {
				return
			}
		}
	}

	// Replace the position reference and invalidate changed block data.
	dirty := c.pos.ref != ref
	c.pos.ref = ref
	if dirty {
		if clearBlock {
			c.pos.blk = nil
			c.pos.shared = false
			c.pos.blkPreWrite = nil
		}
		c.markDirty()
	}
}

// SetRef sets a block reference to the handle at the cursor.
// Adds c to the list of parents for cursor.
// The cursors must be from the same transaction.
// A clean stored block moved under c keeps its ref and is not encoded again.
// Note: SetRef should only be used if refID and cursor are not sub-blocks.
func (c *Cursor) SetRef(refID uint32, cursor *Cursor) {
	// Clear the reference for a nil target and ignore invalid targets.
	if c == nil {
		return
	}
	if cursor == nil {
		c.ClearRef(refID)
		return
	}
	if cursor == c || cursor.pos == c.pos || cursor.t != c.t {
		return
	}
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// Detach the previous target of refID from c.
	if r := c.pos.refHandles.get(refID); r != nil && r.target != nil {
		_ = newCursor(c.t, r.target, c.store).removeParent(c)
	}

	// A sub-block moved under a reference becomes a regular block.
	wasSubBlock := cursor.pos.isSubBlock
	if wasSubBlock {
		cursor.pos.isSubBlock = false
		cursor.pos.parents = nil
	}

	// Link the target to c, dropping the reference if linking fails.
	if cursor.addParent(c, refID) == nil {
		c.pos.refHandles.delete(refID)
		return
	}

	// A clean stored block keeps its ref, and only its new parents change.
	unchanged := !cursor.pos.dirty || cursor.pos.moved
	moved := !wasSubBlock && unchanged && !cursor.pos.ref.GetEmpty()
	cursor.markDirty()
	cursor.pos.moved = moved
}

// MarkDirty marks the cursor location dirty, so that it will be re-written.
//
// Note: if cursor is ephemeral (no transaction) MarkDirty is a no-op.
func (c *Cursor) MarkDirty() {
	if c == nil || c.t == nil {
		return
	}

	c.t.mtx.Lock()
	c.markDirty()
	c.t.mtx.Unlock()
}

// FollowRef follows a block reference, returning a cursor pointing to the next
// block and enqueuing the block for fetching. Does not wait for the block to be
// fetched to return. If the reference is empty, will create a new block.
func (c *Cursor) FollowRef(
	refID uint32,
	blkRef *BlockRef,
) *Cursor {
	if c == nil {
		return nil
	}

	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	return c.followRef(refID, blkRef)
}

// followRef implements followRef assuming the mutex is locked.
func (c *Cursor) followRef(refID uint32, blkRef *BlockRef) *Cursor {
	// Ignore a missing cursor when following a block reference.
	if c == nil {
		return nil
	}

	// Reuse the traversed position for an existing reference.
	ref := c.pos.refHandles.get(refID)
	if ref != nil {
		return newCursor(c.t, ref.target, c.store)
	}

	// Create and attach the referenced position to the cursor graph.
	blkHandle := &handle{ref: blkRef}
	outCursor := newCursor(c.t, blkHandle, c.store)
	_ = outCursor.addParent(c, refID)
	return outCursor
}

// FollowSubBlock follows a sub-block reference, returning a cursor pointing to
// the same block but at a sub-block inside a field. The block is constructed or
// retrieved using the BlockWithSubBlocks interface.
//
// Once FollowSubBlock has been called, the field will be overwritten if dirty.
// If ClearRef is called on the parent then this relation is removed.
//
// Note: there may already be a reference with the same ID, which would be
// returned.
// The cursor must have the block decoded or set with SetBlock.
// The cursor block blk must be a BlockWithSubBlocks.
// If these conditions are not met, returns nil.
func (c *Cursor) FollowSubBlock(refID uint32) *Cursor {
	if c == nil {
		return nil
	}

	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	return c.followSubBlock(refID)
}

// followSubBlock implements followSubBlock
// The cursor must have the block decoded or set with SetBlock.
func (c *Cursor) followSubBlock(refID uint32) *Cursor {
	// Ignore a missing cursor when following a sub-block.
	if c == nil {
		return nil
	}

	// Reuse the traversed position for an existing sub-block.
	ref := c.pos.refHandles.get(refID)
	if ref != nil {
		return newCursor(c.t, ref.target, c.store)
	}

	// Require a loaded block that exposes the requested sub-block.
	cblk := c.pos.blk
	sbBlock, _ := cblk.(BlockWithSubBlocks)
	if sbBlock == nil {
		return nil
	}

	// Resolve the constructor for the requested sub-block.
	sbCtor := sbBlock.GetSubBlockCtor(refID)
	if sbCtor == nil {
		return nil
	}

	// Load the sub-block without creating it, since creating writes the new
	// value into the parent. A missing sub-block of a shared parent is
	// created in the cursor's private copy, which leaves the shared block that
	// other transactions read unchanged.
	sbBlk := sbCtor(false)
	if sbBlk == nil || sbBlk.IsNil() {
		if err := c.pos.ownBlock(); err != nil {
			return nil
		}
		sbCtor = c.pos.blk.(BlockWithSubBlocks).GetSubBlockCtor(refID)
		if sbCtor == nil {
			return nil
		}
		sbBlk = sbCtor(true)
	}
	if sbBlk == nil || sbBlk.IsNil() {
		return nil
	}

	// A writer may change the sub-block in place, so the writer gets a
	// private copy of a sub-block inside a shared block.
	shared := c.pos.shared
	if shared && (c.t == nil || !c.t.readOnly.Load()) {
		cloned, err := CloneBlock(sbBlk)
		sbBlk, _ = cloned.(SubBlock)
		if err != nil || sbBlk == nil {
			return nil
		}
		shared = false
	}

	// Attach the loaded sub-block position to its parent cursor.
	blkHandle := &handle{
		isSubBlock: true,
		blk:        sbBlk,
		shared:     shared,
	}
	outCursor := newCursor(c.t, blkHandle, c.store)
	_ = outCursor.addParent(c, refID)
	return outCursor
}

// SetAsSubBlock sets the cursor position as a sub-block of another block.
//
// Clears any existing parent references.
// Immediately calls ApplySubBlock on the parent block.
//
// May return ErrNotSubBlock or ErrUnexpectedType if the parent is not a block
// with sub-blocks.
func (c *Cursor) SetAsSubBlock(refID uint32, parent *Cursor) error {
	// Require distinct cursors in the same block transaction.
	if c == nil || parent == nil {
		return ErrNilCursor
	}
	if c.t != parent.t {
		return errors.New("cursors must share same block transaction")
	}
	if c == parent {
		return errors.New("cannot set cursor as sub-block of itself")
	}

	// Protect the cursor positions and require loaded parent and child blocks.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}
	if c.pos == nil || c.pos.blk == nil ||
		parent.pos == nil || parent.pos.blk == nil {
		return ErrNilBlock
	}

	// Require a parent that accepts the child as a sub-block, copying a
	// shared parent before changing it.
	if _, ok := parent.pos.blk.(BlockWithSubBlocks); !ok {
		return ErrNotBlockWithSubBlocks
	}
	if err := parent.pos.ownBlock(); err != nil {
		return err
	}
	parentBlkWithSubBlocks := parent.pos.blk.(BlockWithSubBlocks)
	subBlk, ok := c.pos.blk.(SubBlock)
	if !ok {
		return ErrNotSubBlock
	}

	// Keep a position that is already attached. If SetBlock replaced its block,
	// the parent takes the new one when the graph is written, and a detached
	// copy of the parent alone keeps the block the parent was read with.
	prevRef := parent.pos.refHandles.get(refID)
	if prevRef != nil && c.pos == prevRef.target && c.pos.isSubBlock {
		return nil
	}

	// remove all parents
	// sub-block cannot have multiple parents
	_ = c.removeParent(nil)

	// mark as sub-block and add parent
	c.pos.isSubBlock = true
	_ = c.addParent(parent, refID)

	// apply sub-block
	err := parentBlkWithSubBlocks.ApplySubBlock(refID, subBlk)
	if err != nil {
		return err
	}

	// Mark the changed parent dirty.
	parent.markDirty()
	return nil
}

// ClearRef removes the reference handle to the given ref ID.
// Noop if FollowRef has not been previously called with refID.
// Cursors that were generated by Follow() will be detached.
//
// Note: does not clear sub-blocks from the parent object.
// Note; does not clear the BlockRef from the parent object.
func (c *Cursor) ClearRef(refID uint32) {
	if c == nil {
		return
	}
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}
	c.clearRef(refID)
}

// clearRef clears a reference removing the parent edge if necessary.
// expects caller to lock c.t.mtx.
func (c *Cursor) clearRef(refID uint32) {
	// Find the traversed reference to detach from the cursor.
	r := c.pos.refHandles.get(refID)
	if r == nil {
		return
	}

	// clear parent relation
	if tgt := r.target; tgt != nil {
		tgtCursor := newCursor(c.t, tgt, c.store)
		tgtCursor.removeParent(c)
	}

	// clear ref handle
	c.pos.refHandles.delete(refID)
}

// ClearAllRefs clears all references.
// Cursors that were generated by Follow() will be detached.
//
// Note: does not clear sub-blocks from the parent object.
// Note; does not clear the BlockRef from the parent object.
func (c *Cursor) ClearAllRefs() {
	if c == nil {
		return
	}
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	c.clearRefHandles()
}

// Fetch fetches the block data into memory.
// Fetching is performed using a block lookup.
// Returns the transformed decoded version of the data.
// Returns data, dataIsSet, err.
// Returns nil, false, ErrBlockStoreUnavailable if the block store is unset.
// Returns nil, false, nil if the reference is empty.
// Returns nil, false, ErrNotFound if not found (block unavailable).
//
// Fetch keeps nothing: a block the store served without its refs, as a peer
// serves one, is read from that peer again next time. A reader that decodes
// the bytes uses Unmarshal or FetchWithKeep, and a reader of a block that
// holds no refs uses FetchLeaf.
func (c *Cursor) Fetch(ctx context.Context) ([]byte, bool, error) {
	if c == nil {
		return nil, false, nil
	}
	data, _, found, err := c.fetchAt(ctx, c.pos.ref)
	return data, found, err
}

// FetchLeaf is Fetch for a block that holds no refs by construction, such as a
// raw value, a blob chunk or a MessagePack block. A block the store served
// without its refs is kept as the leaf it is, so the next read finds it
// locally. Never use it for a block whose decoded form holds refs: the store
// would record it without them.
func (c *Cursor) FetchLeaf(ctx context.Context) ([]byte, bool, error) {
	if c == nil {
		return nil, false, nil
	}
	return c.fetchLeafAt(ctx, c.pos.ref)
}

// fetchLeafAt is FetchLeaf for the block at ref, read through this cursor's
// transaction and store, so a reader at another position needs no cursor of
// its own. A nil cursor reads nothing. It calls fetchAt directly rather than
// through FetchWithKeep: each batch load runs it on a fresh goroutine, and a
// shallower chain grows that goroutine's stack less.
func (c *Cursor) fetchLeafAt(ctx context.Context, ref *BlockRef) ([]byte, bool, error) {
	// A nil cursor reads nothing.
	if c == nil {
		return nil, false, nil
	}

	// Read the block under a mark that records whether the store asks to keep it.
	fetchCtx, mark := withBlockReadMark(ctx, ref)
	data, _, found, err := c.fetchAt(fetchCtx, ref)
	if err != nil || !found {
		return nil, found, err
	}

	// A leaf holds no refs, so keep it with none.
	if keep := mark.takeKeep(); keep != nil {
		keep(context.WithoutCancel(ctx), Edges{})
	}
	return data, true, nil
}

// FetchWithKeep is Fetch for a caller that decodes the block itself. keep is
// non-nil when the store served the block without refs it asserts and asks to
// keep it once they are known, as KeepDecodedRefs describes: the caller calls
// keep with the edges of the block it decodes from data, as Unmarshal does, or
// drops it when it cannot decode the block.
func (c *Cursor) FetchWithKeep(ctx context.Context) (data []byte, keep func(context.Context, Edges), found bool, err error) {
	// A nil cursor reads nothing.
	if c == nil {
		return nil, nil, false, nil
	}

	// Read the block under a mark that records whether the store asks to keep it.
	fetchCtx, mark := withBlockReadMark(ctx, c.pos.ref)
	data, _, found, err = c.fetchAt(fetchCtx, c.pos.ref)
	if err != nil || !found {
		return nil, nil, found, err
	}
	return data, mark.takeKeep(), true, nil
}

// fetchAt loads the decoded block data at ref, reading through this cursor's
// transaction, store and transformer, none of which depend on the position.
// The store that produced the bytes checked them against ref, returning
// ErrBlockCorrupt on a mismatch, so the cursor decodes and caches them without
// hashing them again. It returns the stored length, so the caller can cache
// the decoded block without copying the stored bytes.
func (c *Cursor) fetchAt(ctx context.Context, ref *BlockRef) ([]byte, int, bool, error) {
	// Read the stored block, and keep its length for the caller's decoded-block
	// cache.
	data, found, err := c.fetchStored(ctx, ref)
	if err != nil || !found {
		return nil, 0, false, err
	}
	stored := len(data)
	data, err = c.decodeStored(ctx, ref, data)
	if err != nil {
		return nil, 0, false, err
	}
	return data, stored, true, nil
}

// fetchStored loads the stored form of the block at ref for fetchAt. It reports
// false for a nil cursor or an empty ref.
func (c *Cursor) fetchStored(ctx context.Context, ref *BlockRef) ([]byte, bool, error) {
	// Skip a nil cursor or an empty ref.
	if c == nil || ref.GetEmpty() {
		return nil, false, nil
	}

	// Read the stored block, or take it from a batch load of it,
	// recording the read and its time on the context's counter.
	data, found, err := c.readBlock(ctx, ref)
	if err != nil || !found {
		if err == nil {
			err = NotFoundError(ref)
		}
		return nil, false, err
	}
	recordAccessLog(ctx, ref, len(data))
	holdRead(ctx, ref)
	return data, true, nil
}

// decodeStored reverses the transformer that encoded the stored data of ref.
func (c *Cursor) decodeStored(ctx context.Context, ref *BlockRef, data []byte) ([]byte, error) {
	// Decode the stored data with the transformer of the conf the ref names,
	// if any. A ref naming a conf the head does not list is not decoded.
	xfrm, err := c.refTransformer(ref)
	if err != nil {
		return nil, err
	}
	if xfrm != nil {
		if trace.IsEnabled() {
			_, task := trace.NewTask(ctx, "db/block/cursor/fetch/decode")
			data, err = xfrm.DecodeBlock(data)
			task.End()
		} else {
			data, err = xfrm.DecodeBlock(data)
		}
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

// readBlock reads the stored bytes of ref, taking them from a batch load of
// it when the context holds one, or from the store once the reader's cold-read
// admission allows. It records the read on the context's counter.
func (c *Cursor) readBlock(ctx context.Context, ref *BlockRef) ([]byte, bool, error) {
	// Take the answer of a batch load, with what its mark recorded.
	counter := ContextReadCounter(ctx)
	if a := takeBatchAnswer(ctx, ref); a != nil {
		blockReadMarkFor(ctx, ref).adopt(a.mark)
		if a.err != nil {
			return nil, false, a.err
		}
		data := a.stored.GetData()
		counter.recordRead(a.stored != nil, len(data), a.elapsed)
		return data, a.stored != nil, nil
	}

	// Find the store to read from, and wait for the reader's admission to it.
	bkt := c.readStore(ctx)
	if bkt == nil {
		return nil, false, ErrBlockStoreUnavailable
	}
	if err := enterColdRead(ctx); err != nil {
		return nil, false, err
	}

	// Read the stored block.
	var started time.Time
	if counter != nil {
		started = time.Now()
	}
	data, found, err := bkt.GetBlock(withoutReadOperationStore(ctx), ref)
	if err == nil {
		counter.recordRead(found, len(data), time.Since(started))
	}
	return data, found, err
}

// Unmarshal fetches and unmarshals the data to a block.
// If already unmarshaled, returns existing data.
// If a sub-block, the sub-block must implement Block.
// If a sub-block, will return the sub-block value or nil.
// ctor is ignored if the cursor is a sub-block.
// Returns nil, nil if ctor is nil and the block is nil.
// Returns nil, nil if the cursor is nil.
// Returns value from ctor() without calling Unmarshal if empty.
// Returns nil, block.ErrNotFound if not found.
func (c *Cursor) Unmarshal(ctx context.Context, ctor func() Block) (Block, error) {
	// Ignore a missing cursor when loading a block.
	if c == nil {
		return nil, nil
	}

	// Read the loaded block and sub-block status under the transaction lock.
	if c.t != nil {
		c.t.mtx.Lock()
	}
	blk := c.pos.blk
	isSubBlock := c.pos.isSubBlock
	if c.t != nil {
		c.t.mtx.Unlock()
	}

	// Require the loaded value to implement the block contract.
	b, err := CastToBlock(blk)
	if err != nil {
		return nil, err
	}

	// Reuse the loaded block when decoding is unnecessary. A block a
	// transaction already decoded is still a read the context's hold keeps.
	if b != nil || ctor == nil || isSubBlock {
		if b != nil && !isSubBlock {
			holdRead(ctx, c.pos.ref)
		}
		return b, nil
	}

	// note: ctor is called before fetch so the decoded cache can key by exact
	// block type before deciding whether storage must be touched.
	b = ctor()
	if b == nil {
		return nil, nil
	}

	// Reuse the block from the cache. A shareable block needs no clone.
	ctx = c.decodedBlockCacheContext(ctx)
	xfrm, err := c.refTransformer(c.pos.ref)
	if err != nil {
		return nil, err
	}
	share := c.t.sharesDecodedBlock(b)
	cacheKey, storeToken, cached, err := c.lookupDecoded(ctx, b, xfrm, share)
	if err != nil {
		return nil, err
	}
	if cached != nil {
		return c.setUnmarshaledBlock(cached, share)
	}

	// returns nil, false, nil if reference was empty.
	// returns nil, false, ErrNotFound if reference was not found.
	// The mark records whether a durable store served the block, and whether
	// the store asks for the block's refs to keep it.
	fetchCtx, mark := withBlockReadMark(ctx, c.pos.ref)
	dat, datFound, err := c.fetchStored(fetchCtx, c.pos.ref)
	if err != nil {
		return nil, err
	}

	// Take the decoded form that came with the bytes. A block of an earlier conf
	// decodes below, which marks its refs.
	stored := len(dat)
	var carried Block
	if datFound && share && TransformID(xfrm) == TransformID(c.transformer()) {
		carried = mark.carriedFor(cacheKey)
	}
	if carried != nil {
		b = carried
	}

	// Decode the fetched bytes of any other block.
	if datFound && carried == nil {
		// Reverse the encoding.
		if dat, err = c.decodeStored(fetchCtx, c.pos.ref, dat); err != nil {
			return nil, err
		}

		// Decode the fetched bytes into the requested block type. The store
		// checked them against the ref, so a failure here is a *DecodeError.
		ContextReadCounter(ctx).recordUnmarshal(len(dat))
		if err := unmarshalDecodedBlock(b, dat); err != nil {
			return nil, &DecodeError{Err: err}
		}
		if v, ok := b.(DecodedBlockValidator); ok {
			if err := v.ValidateDecodedBlock(); err != nil {
				return nil, &DecodeError{Err: err}
			}
		}

		// Mark the refs of a block of an earlier conf with that conf, so
		// each still names its block's encoding when it moves into a block
		// of another conf. The cache shares the block with its marks.
		if id := TransformID(xfrm); id != TransformID(c.transformer()) {
			if err := StampDecodedRefs(b, id); err != nil {
				return nil, err
			}
		}
	}

	// Retain cacheable block data.
	if datFound {
		// Hand the decoded edges to a store that served the block without
		// them, so it can keep the block. These are the edges a write of the
		// block records.
		if keep := mark.takeKeep(); keep != nil {
			if edges, err := ExtractEdges(b); err == nil {
				keep(context.WithoutCancel(ctx), edges)
			}
		}

		// Cache the decoded block of verified stored bytes. Only bytes a
		// durable store served enter the pool shared across transactions.
		// Any other bytes may never be published, so they stay in this read
		// operation's front cache.
		if cacheKey != (decodedBlockCacheKey{}) {
			if err := storeDecodedBlock(ctx, cacheKey, storeToken, b, stored, share, mark); err != nil {
				return nil, err
			}
		}
	}

	return c.setUnmarshaledBlock(b, share)
}

// lookupDecoded looks up the cursor's block in the decoded-block cache of ctx,
// under the type of blk and xfrm, the ref's own transformer, so a block of an
// earlier conf never answers a read under another one. It returns the block or
// nil, with the key and token that store a later fetch of it. The key is zero
// when the cache cannot hold the block. The token is taken before the caller
// fetches, so an invalidation meanwhile refuses the store.
func (c *Cursor) lookupDecoded(ctx context.Context, blk Block, xfrm Transformer, share bool) (decodedBlockCacheKey, decodedBlockCacheStoreToken, Block, error) {
	// Identify the cache entry.
	var token decodedBlockCacheStoreToken
	key, cacheable := decodedBlockCacheKeyFor(c.pos.ref, blk, xfrm)
	if !cacheable {
		ContextReadCounter(ctx).recordUncacheable()
		return decodedBlockCacheKey{}, token, nil, nil
	}

	// Refresh the store state before looking up its decoded block.
	if freshener, ok := c.readStore(ctx).(DecodedBlockCacheFreshener); ok {
		if err := freshener.EnsureDecodedBlockCacheFresh(withoutReadOperationStore(ctx)); err != nil {
			return decodedBlockCacheKey{}, token, nil, err
		}
	}

	// Return the current entry, or the token to store one under.
	cached, ok, err := decodedBlockCacheFromContext(ctx).lookupRead(ctx, c.pos.ref, key, share)
	if err != nil {
		return decodedBlockCacheKey{}, token, nil, err
	}
	if ok {
		return key, token, cached, nil
	}
	return key, decodedBlockCacheStoreTokenFromContext(ctx, key.ref), nil, nil
}

// readStore returns the read-scoped store from the context, falling back
// to the cursor's block store.
func (c *Cursor) readStore(ctx context.Context) StoreOps {
	// Reuse the block store scoped to the current read operation.
	bkt := readOperationContextFromContext(ctx).readStore()
	if bkt != nil {
		return bkt
	}

	// Prefer the transaction view that includes staged blocks.
	if c != nil && c.store == nil && c.t != nil {
		if staged := c.t.GetStagedStore(); staged != nil {
			return staged
		}
	}

	// Resolve the cursor store when no read or staging scope applies.
	bkt, _ = c.GetBlockStore()
	return bkt
}

// decodedBlockCacheContext attaches the transaction's decoded block
// cache to the context when not already present.
func (c *Cursor) decodedBlockCacheContext(ctx context.Context) context.Context {
	// Preserve the context when a transaction cache is unnecessary.
	if decodedBlockCacheFromContext(ctx) != nil || c == nil || c.t == nil {
		return ctx
	}

	// Attach the scope the transaction reads through.
	return WithDecodedBlockCache(ctx, c.t.readCache())
}

// transformer returns the transaction's block transformer, or nil.
func (c *Cursor) transformer() Transformer {
	if c == nil || c.t == nil {
		return nil
	}
	return c.t.xfrm
}

// refTransformer returns the transformer of the block ref names: the
// transaction's own for a ref without a transform id, and otherwise that of
// the earlier conf the id names. A ref at a cursor position carries the id
// of its block's conf, since decoding marks the refs of earlier blocks.
func (c *Cursor) refTransformer(ref *BlockRef) (Transformer, error) {
	return ResolveRefTransformer(c.transformer(), ref)
}

// cacheTransformer returns the transformer that keys the decoded block of
// ref, or nil when ref names a conf the head does not list. No block decodes
// under a nil conf of such a ref, so its key finds nothing.
func (c *Cursor) cacheTransformer(ref *BlockRef) Transformer {
	xfrm, err := c.refTransformer(ref)
	if err != nil {
		return unknownTransformer{}
	}
	return xfrm
}

// unknownTransformer stands for the conf of a ref the head does not list. It
// has no decoded-block cache key, so no cached block answers such a ref.
type unknownTransformer struct{}

// EncodeBlock returns ErrUnknownTransformID.
func (unknownTransformer) EncodeBlock([]byte) ([]byte, error) {
	return nil, ErrUnknownTransformID
}

// DecodeBlock returns ErrUnknownTransformID.
func (unknownTransformer) DecodeBlock([]byte) ([]byte, error) {
	return nil, ErrUnknownTransformID
}

// setUnmarshaledBlock caches the unmarshaled block on the cursor
// position, deduplicating concurrent unmarshal calls. shared marks b as a
// decoded-block cache instance.
func (c *Cursor) setUnmarshaledBlock(b Block, shared bool) (Block, error) {
	// Retain one decoded block per position under the transaction lock.
	var err error
	if c.t != nil {
		c.t.mtx.Lock()
	}
	if c.pos.blk != nil {
		// Retain the existing block when two Unmarshal calls run
		// simultaneously.
		b, err = CastToBlock(c.pos.blk)
	} else {
		c.pos.blk, c.pos.shared = b, shared
	}
	if c.t != nil {
		c.t.mtx.Unlock()
	}

	return b, err
}

// GetRef returns the current cursor reference.
func (c *Cursor) GetRef() *BlockRef {
	if c == nil || c.pos == nil {
		return nil
	}
	return c.pos.ref
}

// unloadedRef returns the stored ref a read of the position would fetch, or
// nil when the position holds its decoded block, is a sub-block, has a change
// of its own, or references no block.
func (c *Cursor) unloadedRef() *BlockRef {
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}
	if c.pos == nil || c.pos.blk != nil || c.pos.isSubBlock || c.pos.dirty || c.pos.ref.GetEmpty() {
		return nil
	}
	return c.pos.ref
}

// GetExistingRef checks if the reference has been traversed already.
// Returns nil if no handle exists for that ref.
func (c *Cursor) GetExistingRef(refID uint32) *Cursor {
	// Require a cursor position before resolving a traversed reference.
	if c == nil || c.pos == nil {
		return nil
	}

	// Protect the reference handles while resolving the target position.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// Return the traversed reference target when it exists.
	ref := c.pos.refHandles.get(refID)
	if ref == nil {
		return nil
	}
	return newCursor(c.t, ref.target, c.store)
}

// SetPreWriteHook sets a hook for final transforms to the block.
//
// Note: the hook should not call any cursor functions that will be locked
// during the Write process.
//
// Also valid for sub-blocks.
func (c *Cursor) SetPreWriteHook(h func(b any) error) {
	if c != nil {
		c.pos.blkPreWrite = h
	}
}

// SetBlock sets a block at the location, and marks the block as dirty.
// If the location is a Block, b should implement Block interface.
// If the location is a SubBlock, b should implement the SubBlock interface.
// If dirty is set, sets the block as dirty.
//
// Clears BlockPreWrite.
func (c *Cursor) SetBlock(b any, dirty bool) {
	// Ignore a missing cursor when replacing its loaded block.
	if c == nil {
		return
	}

	// Protect the cursor position while replacing its loaded block.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// Replace the loaded block and invalidate its previous write hook.
	c.pos.blk, c.pos.shared = b, false
	c.pos.blkPreWrite = nil
	if b == nil {
		c.pos.ref = nil
	}

	// Propagate the changed block state to its ancestors.
	if dirty {
		c.markDirty()
	}
}

// SetSharedBlock sets an immutable shared block at the location without marking
// it dirty. Any subsequent write path clones the block through handle.ownBlock
// before mutating it in place.
func (c *Cursor) SetSharedBlock(b any) {
	// Ignore a missing cursor when attaching its shared block.
	if c == nil {
		return
	}

	// Protect the cursor position while attaching the shared block.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// Attach the shared block and invalidate any previous write hook.
	c.pos.blk, c.pos.shared = b, true
	c.pos.blkPreWrite = nil
	if b == nil {
		c.pos.ref = nil
	}
}

// GetAllRefs returns cursors to all references.
//
// If existingOnly, only returns references that have already been traversed.
// If !existingOnly uses GetSubBlocks and/or GetBlockRefs to list all references.
// If the position blk is empty, returns an empty map.
func (c *Cursor) GetAllRefs(existingOnly bool) (map[uint32]*Cursor, error) {
	// Prepare the reference result for the cursor position.
	m := map[uint32]*Cursor{}
	if c == nil {
		return m, nil
	}

	// Protect the cursor graph while resolving referenced blocks.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// Require a loaded block before enumerating its references.
	if c.pos.blk == nil {
		return m, nil
	}

	// Collect the cursor targets that have already been traversed.
	c.pos.refHandles.forEach(func(refID uint32, refHandle *refHandle) bool {
		if refHandle == nil || refHandle.target == nil {
			return true
		}
		m[refID] = newCursor(c.t, refHandle.target, c.store)
		return true
	})
	if existingOnly {
		return m, nil
	}

	// Resolve the loaded block references into cursor positions.
	posWithRefs, posWithRefsOk := c.pos.blk.(BlockWithRefs)
	if posWithRefsOk {
		// Read the references declared by the loaded block.
		blockRefs, err := posWithRefs.GetBlockRefs()
		if err != nil {
			return nil, err
		}

		// load all block refs to ref handles
		for refID, bref := range blockRefs {
			// Ignore empty block references and targets already collected.
			if bref == nil || bref.GetEmpty() {
				continue
			}
			if _, ok := m[refID]; ok {
				continue
			}

			// Attach the unseen block reference to the cursor graph.
			m[refID] = c.followRef(refID, bref)
		}
	}

	// Resolve the loaded sub-blocks into cursor positions.
	posWithSubBlocks, posWithSubBlocksOk := c.pos.blk.(BlockWithSubBlocks)
	if posWithSubBlocksOk {
		// Read the sub-blocks declared by the loaded block.
		subBlocks := posWithSubBlocks.GetSubBlocks()

		// load all non-nil sub blocks to ref handles
		for refID, blk := range subBlocks {
			// Ignore absent sub-blocks and targets already collected.
			if blk == nil {
				continue
			}
			if _, ok := m[refID]; ok {
				continue
			}

			// Attach the unseen sub-block to the cursor graph.
			m[refID] = c.followSubBlock(refID)
		}
	}
	return m, nil
}

// markDirty marks the position and its ancestors dirty, clearing moved.
// Assumes c.t.mtx is locked.
func (c *Cursor) markDirty() {
	// Ephemeral cursors have nothing to write.
	if c == nil || c.t == nil {
		return
	}
	c.t.dirty = true
	if c.pos == nil {
		return
	}

	// Walk up until reaching positions already dirty with changed content.
	stk := []*handle{c.pos}
	for len(stk) != 0 {
		v := stk[len(stk)-1]
		stk = stk[:len(stk)-1]
		if v.dirty && !v.moved {
			continue
		}
		v.dirty = true
		v.moved = false
		for _, ref := range v.parents {
			stk = append(stk, ref.src)
		}
	}
}

// addParent adds the given cursor as a parent of the location.
// assumes c.t.mtx is locked.
func (c *Cursor) addParent(parent *Cursor, refID uint32) *refHandle {
	// Require distinct parent and child positions before linking them.
	if parent == nil || parent.pos == nil || c == nil || c.pos == nil {
		return nil
	}
	if parent.pos == c.pos {
		// self edge: not allowed
		return nil
	}

	// Detach the previous target of the parent reference.
	if oldEdge := parent.pos.refHandles.get(refID); oldEdge != nil && oldEdge.target != nil {
		oldEdge.target.removeParent(oldEdge.src)
	}

	// Link the child position to its new parent.
	nedge := &refHandle{
		id:     refID,
		src:    parent.pos,
		target: c.pos,
	}
	c.pos.addParent(nedge)

	// Retain the parent reference and propagate the child dirty state.
	parent.pos.refHandles.set(refID, nedge)
	if c.pos.dirty && !parent.pos.dirty {
		// mark parent dirty if necessary
		parent.markDirty()
	}
	return nedge
}

// removeParent removes the given cursor location as a parent.
// if parent == nil, removes all parents
//
// returns the old removed refhandles.
func (c *Cursor) removeParent(parent *Cursor) []*refHandle {
	// Require a cursor position before removing parent edges.
	if c == nil || c.pos == nil {
		return nil
	}

	// Detach the requested parent edges from the cursor position.
	var removed []*refHandle
	if parent == nil || parent.pos == nil {
		// remove all parents
		removed = c.pos.parents
		c.pos.parents = nil
	} else {
		removed = c.pos.removeParent(parent.pos)
	}

	// Remove parent reference handles that still target the detached edges.
	for _, ref := range removed {
		if ref.src.refHandles.get(ref.id) == ref {
			ref.src.refHandles.delete(ref.id)
		}
	}
	return removed
}

// clearRefHandles clears all ref handles.
// expects tx mtx to be locked.
func (c *Cursor) clearRefHandles() {
	// Skip handles with no traversed outgoing references.
	if c.pos.refHandles.len() == 0 {
		return
	}

	// Detach every target parent edge and drop the outgoing table.
	c.pos.refHandles.forEach(func(_ uint32, r *refHandle) bool {
		if tgt := r.target; tgt != nil && c.t != nil {
			tgtCursor := newCursor(c.t, tgt, c.store)
			tgtCursor.removeParent(c)
		}
		return true
	})
	c.pos.refHandles.clear()
}

// copyToRecursive detaches and/or copies to a new tx.
// caller must lock mtxs as needed.
func (c *Cursor) copyToRecursive(targetCs *Cursor, cloneBlocks, markDirty bool) {
	// clone cursors down the tree
	remap := make(map[*handle]*handle, c.pos.refHandles.len()+1)

	// Reconnect copied positions to their copied parent handles.
	updParents := func(prevPos, nextPos *handle) {
		// Rebuild the copied position parent edges from the handle map.
		prevParents := prevPos.parents
		nextPos.parents = make([]*refHandle, 0, len(prevParents))
		for _, parent := range prevParents {
			// Ignore parents outside the copied portion of the graph.
			rstk, ok := remap[parent.src]
			if !ok {
				continue
			}

			// Reuse or create the edge connecting the copied positions.
			var nrh *refHandle
			if parent.src == rstk && parent.target == nextPos {
				nrh = parent
			} else {
				nrh = &refHandle{
					id:     parent.id,
					src:    rstk,
					target: nextPos,
				}
			}

			// Retain the edge on both copied positions.
			nextPos.parents = append(nextPos.parents, nrh)
			rstk.refHandles.set(nrh.id, nrh)

			// Sub-blocks are not updated here. A read-only transaction
			// never writes, so it skips the update. A writer copies a
			// shared block before changing it.
			if !nextPos.isSubBlock && (targetCs.t == nil || !targetCs.t.readOnly.Load()) && rstk.ownBlock() == nil {
				if rblk, ok := rstk.blk.(BlockWithRefs); ok {
					// note: ignoring error here
					_ = rblk.ApplyBlockRef(nrh.id, nextPos.ref)
				}
			}
		}
	}

	// Traverse the source graph and map each position to its copy.
	prevRoot, nextRoot := c.pos, targetCs.pos
	stk := []*handle{prevRoot}
	for len(stk) != 0 {
		// Take the next source position from the traversal stack.
		nstk := stk[len(stk)-1]
		stk = stk[:len(stk)-1]

		// Reconnect parents when a shared source position is revisited.
		if _, ok := remap[nstk]; ok {
			// ensure all parents are updated
			updParents(nstk, nstk)
			continue
		}

		// Reuse the target root or clone the source child position.
		rstk := nstk
		if rstk == prevRoot {
			// reuse target root *handle
			rstk = nextRoot
		} else {
			rstk = nstk.Clone()
		}

		// update parents
		updParents(nstk, rstk)

		// clone block or clear if unable
		if cloneBlocks {
			// Clone the position's own block when the parent's copy may lack it:
			// for a block, and for a dirty sub-block, which SetBlock may have
			// replaced. A write of the graph takes a dirty sub-block the same way.
			rstk.blk, rstk.shared = nil, false
			if !nstk.isSubBlock || nstk.dirty {
				// may return nil, ignore errors
				rstk.blk, _ = CloneBlock(nstk.blk)
			}
			cloned := rstk.blk != nil

			// Recover any other sub-block from its already copied parent.
			if nstk.isSubBlock && !cloned && len(rstk.parents) != 0 {
				// attempt to re-get the already cloned sub-block
				pref := rstk.parents[0]
				psub, ok := pref.src.blk.(BlockWithSubBlocks)
				if ok {
					ctor := psub.GetSubBlockCtor(pref.id)
					if ctor != nil {
						rstk.blk = ctor(true)
					}
				}
			}

			// Clone a sub-block that could not be recovered from a parent.
			if nstk.isSubBlock && rstk.blk == nil {
				// may return nil, ignore errors
				rstk.blk, _ = CloneBlock(nstk.blk)
				cloned = rstk.blk != nil
			}

			// Give each copied parent the sub-block cloned for it.
			if nstk.isSubBlock && cloned {
				for _, pref := range rstk.parents {
					psub, ok := pref.src.blk.(BlockWithSubBlocks)
					if ok {
						subBlk, ok := rstk.blk.(SubBlock)
						if ok {
							_ = psub.ApplySubBlock(pref.id, subBlk)
						}
					}
				}
			}
		}

		// Mark copied positions for writing when requested.
		if markDirty {
			rstk.dirty = true
		}

		// traverse child nodes
		nstk.refHandles.forEach(func(_ uint32, ref *refHandle) bool {
			stk = append(stk, ref.target)
			return true
		})

		// Retain the copied handle for subsequent parent reconstruction.
		remap[nstk] = rstk
	}
}
